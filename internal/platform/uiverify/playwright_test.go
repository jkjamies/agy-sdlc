package uiverify

import (
	"strings"
	"testing"
)

func TestValidViewport(t *testing.T) {
	w, h, ok := ValidViewport("1280x720")
	if !ok || w != 1280 || h != 720 {
		t.Fatalf("ValidViewport(1280x720) = (%d, %d, %v)", w, h, ok)
	}
	w, h, ok = ValidViewport(" 390X844 ")
	if !ok || w != 390 || h != 844 {
		t.Fatalf("ValidViewport(390X844) = (%d, %d, %v)", w, h, ok)
	}
	for _, bad := range []string{"", "1280", "1280x720x2", "abcx720", "1280xdef", "100x720", "1280x100", "5000x720", "1280x3000"} {
		if _, _, ok := ValidViewport(bad); ok {
			t.Errorf("ValidViewport(%q) = true; want false", bad)
		}
	}
}

func TestOriginsAndSSRFDefense(t *testing.T) {
	if !IsLoopbackHost("localhost") || !IsLoopbackHost("127.0.0.1") || !IsLoopbackHost("::1") || IsLoopbackHost("example.com") {
		t.Error("unexpected IsLoopbackHost result")
	}
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{"http://127.0.0.1:3000", "http://127.0.0.1:3000"},
		{"http://127.0.0.1:0", "http://127.0.0.1:0"},
		{"http://127.0.0.1:03000", "http://127.0.0.1:3000"},
		{"HTTP://LocalHost:80/", "http://localhost"},
		{"http://localhost:080/", "http://localhost"},
		{"https://app.example.test:443", "https://app.example.test"},
		{"https://app.example.test:00443", "https://app.example.test"},
		{"http://[::1]:3000", "http://[::1]:3000"},
		{"http://[0:0:0:0:0:0:0:1]:3000", "http://[::1]:3000"},
	} {
		got, err := NormalizeOrigin(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("NormalizeOrigin(%q) = (%q, %v); want %q", tc.raw, got, err, tc.want)
		}
		if err := ValidateOrigin(tc.raw); err != nil {
			t.Errorf("ValidateOrigin(%q) = %v", tc.raw, err)
		}
	}
	for _, bad := range []string{
		"",
		"http://user:pass@127.0.0.1:3000",
		"http://*.example.com",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"http://127.0.0.1:3000/path",
		"http://127.0.0.1:3000?a=1",
		"https://app.example.test?",
		"http://127.0.0.1:3000#frag",
		"https://app.example.test#",
		"http://localhost:65536",
		"http://169.254.169.254",
		"http://169.254.169.254.",
		"http://0xa9fea9fe",
		"http://2852039166",
		"http://0251.0376.0251.0376",
		"http://169.254.43518",
		"http://[::ffff:169.254.169.254]",
		"http://[::1%25lo0]:3000",
		"http://\uff11\uff16\uff19\u3002\uff12\uff15\uff14\u3002\uff11\uff16\uff19\u3002\uff12\uff15\uff14",
		"http://169\u3002254\u3002169\u3002254",
		"http://127.0.0.1:3000\\@evil.example",
		"http://metadata.google.internal",
		"http://[fd00:ec2::254]",
		"http://[fe80::1]",
		"http://0.0.0.0:3000",
		"http://",
		"http://127.0.0.1:3000\n",
	} {
		if err := ValidateOrigin(bad); err == nil {
			t.Errorf("ValidateOrigin(%q) succeeded; want error", bad)
		}
	}

	origins, err := EffectiveAllowedOrigins("http://127.0.0.1:3000/login", []string{"http://127.0.0.1:3000", "https://api.example.test"})
	if err != nil || len(origins) != 2 {
		t.Fatalf("EffectiveAllowedOrigins = (%v, %v)", origins, err)
	}
	if err := URLAllowed("/dashboard", origins); err != nil {
		t.Errorf("relative path rejected: %v", err)
	}
	if err := URLAllowed("http://127.0.0.1:3000/settings", origins); err != nil {
		t.Errorf("target origin rejected: %v", err)
	}
	if err := URLAllowed("https://api.example.test/v1", origins); err != nil {
		t.Errorf("allowed origin rejected: %v", err)
	}
	if err := URLAllowed("http://127.0.0.1:03000/settings", origins); err != nil {
		t.Errorf("leading-zero port on target origin rejected: %v", err)
	}
	if err := URLAllowed("https://api.example.test:00443/v1", origins); err != nil {
		t.Errorf("leading-zero default port on allowed origin rejected: %v", err)
	}
	v6Origins, err := EffectiveAllowedOrigins("http://[0:0:0:0:0:0:0:1]:3000/app", nil)
	if err != nil || len(v6Origins) != 1 || v6Origins[0] != "http://[::1]:3000" {
		t.Fatalf("EffectiveAllowedOrigins(expanded ipv6) = (%v, %v)", v6Origins, err)
	}
	if err := URLAllowed("http://[::1]:3000/login", v6Origins); err != nil {
		t.Errorf("canonical IPv6 origin did not match expanded IPv6 target: %v", err)
	}
	if err := URLAllowed(" /dashboard ", origins); err != nil {
		t.Errorf("space-padded relative path rejected: %v", err)
	}
	for _, bad := range []string{"", "/login\t", "\n/login", "//evil.example/x", `/\evil.example/x`, `\/evil.example/x`, "https://evil.example/x", "http://127.0.0.1:65536/x", "http://169.254.169.254/latest", "http://0xa9fea9fe/latest", "http://2852039166/latest", "http://169\u3002254\u3002169\u3002254/latest", "file:///etc/hosts", "http://u:p@127.0.0.1:3000"} {
		if err := URLAllowed(bad, origins); err == nil {
			t.Errorf("URLAllowed(%q) succeeded; want error", bad)
		}
	}
	if _, err := EffectiveAllowedOrigins("http://169.254.169.254", nil); err == nil {
		t.Error("expected metadata target URL to fail")
	}
	if _, err := EffectiveAllowedOrigins("http://127.0.0.1:3000", []string{"file:///tmp"}); err == nil {
		t.Error("expected bad allowed origin to fail")
	}
}

func TestValidatePlaywrightFlow(t *testing.T) {
	validFlow := `{
		"url": "/login",
		"viewport": "1280x720",
		"steps": [
			{"action": "goto", "url": "/login"},
			{"action": "fill", "locator": {"label": "Email"}, "value": "user@example.test"},
			{"action": "type", "locator": {"placeholder": "Password"}, "value": "demo-only"},
			{"action": "click", "locator": {"role": "button", "name": "Sign in", "exact": true}},
			{"action": "hover", "locator": {"test_id": "profile-menu"}},
			{"action": "select", "locator": {"css": "select[name='role']"}, "value": "member"},
			{"action": "check", "locator": {"text": "Remember me"}},
			{"action": "uncheck", "locator": {"text": "Remember me"}},
			{"action": "press", "key": "Enter"},
			{"action": "wait_for", "text": "Dashboard", "timeout_ms": 5000},
			{"action": "expect_visible", "locator": {"role": "heading", "name": "Dashboard"}},
			{"action": "expect_hidden", "locator": {"test_id": "spinner"}},
			{"action": "expect_text", "text": "Welcome"},
			{"action": "expect_url", "url": "/dashboard"},
			{"action": "expect_no_console_errors"},
			{"action": "expect_no_failed_requests"},
			{"action": "screenshot", "path": "screenshots/01-dashboard.png"}
		]
	}`
	if err := ValidatePlaywrightFlow(validFlow); err != nil {
		t.Fatalf("ValidatePlaywrightFlow(valid) = %v", err)
	}
	if err := ValidatePlaywrightFlowWithOrigins(validFlow, "http://127.0.0.1:3000", nil); err != nil {
		t.Fatalf("ValidatePlaywrightFlowWithOrigins(valid) = %v", err)
	}

	leak := "ghp_" + strings.Repeat("a", 36)
	escapedLeak := `\u0067\u0068\u0070\u005f` + strings.Repeat("a", 36)
	badCases := []struct {
		name   string
		raw    string
		target string
		want   string
	}{
		{"empty", "   ", "", "empty"},
		{"oversized", strings.Repeat(" ", MaxPlaywrightFlowBytes+1), "", "at most"},
		{"invalid json", "{bad", "", "parse"},
		{"unknown field", `{"unknown":1,"steps":[{"action":"expect_no_console_errors"}]}`, "", "parse"},
		{"unknown field secret", `{"` + leak + `":1,"steps":[{"action":"expect_no_console_errors"}]}`, "", "parse"},
		{"trailing data", `{"steps":[{"action":"expect_no_console_errors"}]} {}`, "", "trailing"},
		{"credential leak", `{"steps":[{"action":"fill","locator":{"label":"Tok"},"value":"` + leak + `"}]}`, "", "credential"},
		{"unicode escaped credential leak", `{"steps":[{"action":"fill","locator":{"label":"Tok"},"value":"` + escapedLeak + `"}]}`, "", "credential"},
		{"unicode escaped flow url credential leak", `{"url":"/` + escapedLeak + `","steps":[{"action":"expect_no_console_errors"}]}`, "", "credential"},
		{"unicode escaped locator credential leak", `{"steps":[{"action":"click","locator":{"text":"` + escapedLeak + `"}}]}`, "", "credential"},
		{"backslash relative flow url", `{"url":"/\\evil.example/x","steps":[{"action":"expect_no_console_errors"}]}`, "http://127.0.0.1:3000", "flow.url"},
		{"backslash relative goto url", `{"steps":[{"action":"goto","url":"/\\evil.example/x"}]}`, "http://127.0.0.1:3000", "steps[0].url"},
		{"hex metadata goto url", `{"steps":[{"action":"goto","url":"http://0xa9fea9fe/latest"}]}`, "http://127.0.0.1:3000", "steps[0].url"},
		{"bad flow url", `{"url":"http://169.254.169.254","steps":[{"action":"expect_no_console_errors"}]}`, "", "flow.url"},
		{"disallowed origin", `{"steps":[{"action":"goto","url":"https://evil.example"}]}`, "http://127.0.0.1:3000", "outside allowed origins"},
		{"bad viewport", `{"viewport":"10x10","steps":[{"action":"expect_no_console_errors"}]}`, "", "viewport"},
		{"no steps", `{"steps":[]}`, "", "1.."},
		{"unknown action", `{"steps":[{"action":"evaluate"}]}`, "", "not an allowed"},
		{"bad timeout", `{"steps":[{"action":"expect_no_console_errors","timeout_ms":999999}]}`, "", "timeout_ms"},
		{"control char value", "{\"steps\":[{\"action\":\"press\",\"key\":\"Enter\\u0000\"}]}", "", "control"},
		{"click missing locator", `{"steps":[{"action":"click"}]}`, "", "requires locator"},
		{"fill missing locator", `{"steps":[{"action":"fill","value":"x"}]}`, "", "requires locator"},
		{"select missing value", `{"steps":[{"action":"select","locator":{"label":"S"}}]}`, "", "requires value"},
		{"press missing key", `{"steps":[{"action":"press"}]}`, "", "requires key"},
		{"wait_for empty", `{"steps":[{"action":"wait_for"}]}`, "", "requires locator, text, or url"},
		{"wait_for oversized url", `{"steps":[{"action":"wait_for","url":"/` + strings.Repeat("a", MaxPlaywrightFieldLen) + `"}]}`, "", "exceeds"},
		{"wait_for control url with text", "{\"steps\":[{\"action\":\"wait_for\",\"text\":\"ok\",\"url\":\"/ok\\u0007\"}]}", "", "control"},
		{"app secret viewport", `{"viewport":"custom-app-secret-value","steps":[{"action":"expect_no_console_errors"}]}`, "", "viewport"},
		{"app secret action", `{"steps":[{"action":"custom-app-secret-value"}]}`, "", "not an allowed"},
		{"app secret disallowed origin", `{"steps":[{"action":"goto","url":"https://custom-app-secret-value.example"}]}`, "http://127.0.0.1:3000", "outside allowed origins"},
		{"expect_text empty", `{"steps":[{"action":"expect_text"}]}`, "", "requires text"},
		{"expect_url empty", `{"steps":[{"action":"expect_url"}]}`, "", "requires valid url"},
		{"screenshot traversal", `{"steps":[{"action":"screenshot","path":"../escape.png"}]}`, "", "clean relative .png"},
		{"screenshot wrong ext", `{"steps":[{"action":"screenshot","path":"shot.jpg"}]}`, "", "clean relative .png"},
		{"locator multiple strategies", `{"steps":[{"action":"click","locator":{"role":"button","text":"Go"}}]}`, "", "exactly one"},
		{"locator name without role", `{"steps":[{"action":"click","locator":{"text":"Go","name":"Btn"}}]}`, "", "requires role"},
		{"locator css javascript", `{"steps":[{"action":"click","locator":{"css":"a[href='javascript:alert(1)']"}}]}`, "", "disallowed scheme"},
		{"locator control char", "{\"steps\":[{\"action\":\"click\",\"locator\":{\"text\":\"hi\\u0007\"}}]}", "", "control"},
		{"bad target url", `{"steps":[{"action":"expect_no_console_errors"}]}`, "http://169.254.169.254", "target url"},
	}
	const appSecret = "custom-app-secret-value"
	for _, tc := range badCases {
		err := ValidatePlaywrightFlowWithOrigins(tc.raw, tc.target, nil)
		if err != nil && (strings.Contains(err.Error(), leak) || strings.Contains(err.Error(), appSecret)) {
			t.Errorf("%s: error leaked rejected value or credential fixture", tc.name)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: validation error did not match expected substring %q (errNil=%t)", tc.name, tc.want, err == nil)
		}
	}
}

func TestPlaywrightSetupStepsAndAssertionDetection(t *testing.T) {
	if MaxAllowedOrigins != 64 {
		t.Fatalf("MaxAllowedOrigins = %d, want 64", MaxAllowedOrigins)
	}
	valid := `{"url":"/","setup_steps":[{"action":"goto","url":"/login"},{"action":"click","locator":{"role":"button","name":"Continue"}}],"steps":[{"action":"expect_visible","locator":{"text":"Dashboard"}}]}`
	if err := ValidatePlaywrightFlowWithOrigins(valid, "http://127.0.0.1:3000", nil); err != nil {
		t.Fatalf("ValidatePlaywrightFlowWithOrigins(valid setup_steps) = %v", err)
	}
	if !HasPlaywrightAssertion(valid) || !FlowHasAssertion(ProviderPlaywright, valid) {
		t.Fatal("expected HasPlaywrightAssertion/FlowHasAssertion true for flow with expect_visible")
	}

	noAssert := `{"setup_steps":[{"action":"goto","url":"/"}],"steps":[{"action":"click","locator":{"text":"Go"}}]}`
	if HasPlaywrightAssertion(noAssert) || FlowHasAssertion(ProviderPlaywright, noAssert) {
		t.Fatal("expected HasPlaywrightAssertion false for flow without expect_* action")
	}
	if HasPlaywrightAssertion("{bad json") {
		t.Fatal("expected HasPlaywrightAssertion false on invalid JSON")
	}

	badSetup := `{"setup_steps":[{"action":"goto","url":"https://evil.example"}],"steps":[{"action":"expect_no_console_errors"}]}`
	if err := ValidatePlaywrightFlowWithOrigins(badSetup, "http://127.0.0.1:3000", nil); err == nil || !strings.Contains(err.Error(), "setup_steps[0].url") {
		t.Fatalf("ValidatePlaywrightFlowWithOrigins(bad setup origin) = %v, want setup_steps[0].url error", err)
	}
	leak := "ghp_" + strings.Repeat("b", 36)
	secretSetup := `{"setup_steps":[{"action":"fill","locator":{"label":"Tok"},"value":"` + leak + `"}],"steps":[{"action":"expect_no_console_errors"}]}`
	if err := ValidatePlaywrightFlowWithOrigins(secretSetup, "", nil); err == nil || !strings.Contains(err.Error(), "credential") {
		t.Fatalf("ValidatePlaywrightFlowWithOrigins(secret in setup_steps) = %v, want credential error", err)
	}

	// Combined setup_steps + steps cap.
	var many strings.Builder
	many.WriteString(`{"setup_steps":[`)
	for i := range 31 {
		if i > 0 {
			many.WriteByte(',')
		}
		many.WriteString(`{"action":"press","key":"Tab"}`)
	}
	many.WriteString(`],"steps":[`)
	for i := range 30 {
		if i > 0 {
			many.WriteByte(',')
		}
		many.WriteString(`{"action":"expect_no_console_errors"}`)
	}
	many.WriteString(`]}`)
	if err := ValidatePlaywrightFlowWithOrigins(many.String(), "", nil); err == nil || !strings.Contains(err.Error(), "including setup_steps") {
		t.Fatalf("ValidatePlaywrightFlowWithOrigins(61 total steps) = %v, want combined cap error", err)
	}

	// Maestro assertion detection.
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"block assertVisible", "appId: com.example.app\n---\n- launchApp\n- assertVisible: Done\n", true},
		{"block assertNotVisible", "appId: com.example.app\n---\n- assertNotVisible:\n    text: Spinner\n", true},
		{"flow mapping assertTrue", "appId: com.example.app\n---\n- {assertTrue: \"true\"}\n", true},
		{"flow mapping second key assertWithAI", "appId: com.example.app\n---\n- {optional: true, assertWithAI: \"looks right\"}\n", true},
		{"flow mapping nested map", "appId: com.example.app\n---\n- {repeat: {times: 2}, assertNoDefectsWithAI: \"\"}\n", true},
		{"flow mapping escaped quote", "appId: com.example.app\n---\n- {tapOn: \"a\\\"b\", assertVisible: \"c\"}\n", true},
		{"flow mapping single quoted", "appId: com.example.app\n---\n- {'tapOn': 'x,y', 'assertVisible': 'ok'}\n", true},
		{"flow mapping no assertion", "appId: com.example.app\n---\n- {tapOn: \"Save\", optional: true}\n", false},
		{"quoted scalar assertNoDefectsWithAI", "appId: com.example.app\n---\n- \"assertNoDefectsWithAI\"\n", true},
		{"nested block mapping", "appId: com.example.app\n---\n- repeat:\n    commands:\n      - assertWithAI: \"ok\"\n", true},
		{"block scalar skip", "appId: com.example.app\n---\n- evalScript: |\n    assertVisible: fake\n- tapOn: Save\n", false},
		{"comment only", "appId: com.example.app\n---\n# assertVisible: fake\n- launchApp\n- tapOn: Save\n", false},
		{"no assertion", "appId: com.example.app\n---\n- launchApp\n- tapOn: Save\n", false},
		{"empty", "   ", false},
	} {
		if got := HasMaestroAssertion(tc.raw); got != tc.want {
			t.Errorf("HasMaestroAssertion(%s) = %t, want %t", tc.name, got, tc.want)
		}
		if got := FlowHasAssertion(ProviderMaestro, tc.raw); got != tc.want {
			t.Errorf("FlowHasAssertion(maestro, %s) = %t, want %t", tc.name, got, tc.want)
		}
	}
	if FlowHasAssertion(ProviderPlaywright, "{invalid-json") {
		t.Fatal("FlowHasAssertion(playwright, invalid) = true, want false")
	}
	if FlowHasAssertion("unknown", valid) {
		t.Fatal("FlowHasAssertion(unknown) = true, want false")
	}
}
