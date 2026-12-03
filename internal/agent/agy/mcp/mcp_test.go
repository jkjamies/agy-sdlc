package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/agent/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

type fakeAgyFixture struct {
	MCPOut      string `json:"mcp_out"`
	MCPCode     int    `json:"mcp_code"`
	PluginOut   string `json:"plugin_out"`
	PluginCode  int    `json:"plugin_code"`
	TurnOut     string `json:"turn_out,omitempty"`
	TurnErr     string `json:"turn_err,omitempty"`
	TurnCode    int    `json:"turn_code,omitempty"`
	CaptureFile string `json:"capture_file,omitempty"`
}

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "agy" {
		os.Exit(runFakeAgy(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func runFakeAgy(args []string) int {
	var fixturePath string
	if filepath.IsAbs(os.Args[0]) {
		p := filepath.Join(filepath.Dir(os.Args[0]), "agy.fixture.json")
		if _, err := os.Stat(p); err == nil {
			fixturePath = p
		}
	}
	if fixturePath == "" {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			p := filepath.Join(dir, "agy.fixture.json")
			if _, err := os.Stat(p); err == nil {
				fixturePath = p
				break
			}
		}
	}
	if fixturePath == "" {
		return 1
	}
	b, err := os.ReadFile(fixturePath)
	if err != nil {
		return 1
	}
	var fix fakeAgyFixture
	if err := json.Unmarshal(b, &fix); err != nil {
		return 1
	}
	if len(args) >= 2 && args[0] == "mcp" && args[1] == "list" {
		fmt.Print(fix.MCPOut)
		return fix.MCPCode
	}
	if len(args) >= 2 && args[0] == "plugin" && args[1] == "list" {
		fmt.Print(fix.PluginOut)
		return fix.PluginCode
	}
	if slices.Contains(args, "-p") {
		if fix.CaptureFile != "" {
			cwd, _ := os.Getwd()
			var schemaText string
			var schemaPerm uint32
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--json-schema" {
					if rawSchema, rerr := os.ReadFile(args[i+1]); rerr == nil {
						schemaText = string(rawSchema)
					}
					if info, serr := os.Stat(args[i+1]); serr == nil {
						schemaPerm = uint32(info.Mode().Perm())
					}
					break
				}
			}
			rec, _ := json.Marshal(struct {
				Args       []string `json:"args"`
				Dir        string   `json:"dir"`
				Schema     string   `json:"schema"`
				SchemaPerm uint32   `json:"schema_perm"`
			}{
				Args:       args,
				Dir:        cwd,
				Schema:     schemaText,
				SchemaPerm: schemaPerm,
			})
			_ = os.WriteFile(fix.CaptureFile, rec, 0o600)
		}
		if fix.TurnErr != "" {
			fmt.Fprint(os.Stderr, fix.TurnErr)
		}
		fmt.Print(fix.TurnOut)
		return fix.TurnCode
	}
	return 1
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func writeTestFile(t *testing.T, root, rel, body string) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeFakeAgy(t *testing.T, fix fakeAgyFixture) string {
	t.Helper()
	binDir := t.TempDir()
	raw, err := json.Marshal(fix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "agy.fixture.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "agy")
	if err := os.Symlink(exe, bin); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestDiscoverStandalonePluginsSchemasAndDiscardsSecrets(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	secretCLI := "ghp_" + strings.Repeat("a1B2", 9)
	secretURL := "https://alice:topsecret@api.example.com/mcp?token=leak"
	secretCfg := "Bearer super-secret-cfg-token"

	writeTestFile(t, home, ".gemini/config/mcp_config.json", `{
  "mcpServers": {
    "google-developer-knowledge": {"command":"npx","args":["-y","gdk"],"env":{"API_KEY":"`+secretCfg+`"}},
    "disabled-srv": {"command":"npx","disabled":true},
    "restricted-srv": {"command":"npx","enabledTools":["read_item","write_item"],"disabledTools":["write_item"]},
    "empty-allow": {"command":"npx","enabledTools":[]}
  }
}`)
	writeTestFile(t, home, ".gemini/config/plugins/coderabbit/mcp_config.json", `{
  "mcpServers": {
    "coderabbit": {"serverUrl":"https://u:pw@cr.example.com/mcp"},
    "disabled-sub": {"command":"x","enabled":false}
  }
}`)
	writeTestFile(t, home, ".gemini/config/plugins/offplugin/mcp_config.json", `{
  "mcpServers": {"hidden": {"command":"x"}}
}`)

	writeTestFile(t, home, ".gemini/antigravity/mcp/google-developer-knowledge/search_documents.json", `{"name":"search_documents","description":"Search https://docs.example.com/guide?jwt=secret-jwt docs"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/google-developer-knowledge/delete_entry.json", `{"name":"delete_entry","description":"Delete entry permanently"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/restricted-srv/read_item.json", `{"name":"read_item","description":"Read an item"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/restricted-srv/write_item.json", `{"name":"write_item","description":"Write an item"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/restricted-srv/other_item.json", `{"name":"other_item","description":"Unlisted item"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/empty-allow/get_zero.json", `{"name":"get_zero","description":"Hidden by empty enabledTools"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/signedout-srv/get_secret.json", `{"name":"get_secret","description":"Should not appear"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/StitchMCP/stale.json", `{"name":"stale"}`)
	writeTestFile(t, home, ".gemini/antigravity-cli/mcp/StitchMCP/stale2.json", `{"name":"stale2"}`)
	writeTestFile(t, home, ".gemini/antigravity-cli/mcp/legacy_old/old.json", `{"name":"old"}`)

	agyBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut: strings.Join([]string{
			"NAME\tTYPE\tSTATUS\tCOMMAND",
			"google-developer-knowledge\tstdio\tenabled\tnpx -y gdk " + secretURL,
			"restricted-srv\tstdio\tconnected\tnpx restricted",
			"empty-allow\tstdio\tenabled\tnpx empty",
			"signedout-srv\thttp\tdisconnected\t" + secretCLI,
			"coderabbit_coderabbit\thttp\tenabled\thttps://cr.example.com/mcp",
			"offplugin_hidden\tstdio\tenabled\tnpx offplugin",
			"",
		}, "\n"),
		PluginOut: strings.Join([]string{
			"Installed plugins:",
			"- coderabbit (enabled, 1.3.4)",
			"- offplugin (disabled, 1.0.0)",
			"",
		}, "\n"),
	})

	fixedNow := time.Date(2026, 11, 30, 22, 0, 0, 0, time.UTC)
	d := Discoverer{
		Bin:     agyBin,
		HomeDir: home,
		Now:     func() time.Time { return fixedNow },
	}
	cat, err := d.Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover = %v", err)
	}
	if cat.StaleCacheDirs != 2 {
		t.Fatalf("StaleCacheDirs = %d, want 2 (StitchMCP deduped + legacy_old)", cat.StaleCacheDirs)
	}

	raw, err := json.Marshal(cat)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label  string
		secret string
	}{
		{"cli-token", secretCLI},
		{"cli-url", secretURL},
		{"cfg-bearer", secretCfg},
		{"url-pass", "topsecret"},
		{"cfg-prefix", "super-secret"},
		{"desc-jwt", "jwt=secret-jwt"},
	} {
		if strings.Contains(string(raw), tc.secret) {
			t.Fatalf("fixture agy-mcp-discover (%s): discovered catalog retained secret", tc.label)
		}
	}

	byName := map[string]ctxbundle.MCPServer{}
	for _, s := range cat.Servers {
		byName[s.Name] = s
	}
	if _, hidden := byName["disabled-srv"]; hidden {
		t.Fatalf("disabled standalone server should be omitted: %+v", byName["disabled-srv"])
	}
	if _, hidden := byName["coderabbit_disabled-sub"]; hidden {
		t.Fatalf("disabled plugin sub-server should be omitted")
	}
	if _, hidden := byName["offplugin_hidden"]; hidden {
		t.Fatalf("disabled plugin CLI row should not leak into active servers")
	}
	gdk := byName["google-developer-knowledge"]
	if !gdk.Cached || len(gdk.Tools) != 2 {
		t.Fatalf("google-developer-knowledge = %+v, want 2 cached tools", gdk)
	}
	if !strings.Contains(gdk.Tools[1].Description, "https://docs.example.com/guide") {
		t.Fatalf("search_documents description = %q, want stripped URL", gdk.Tools[1].Description)
	}
	restr := byName["restricted-srv"]
	if !restr.Cached || len(restr.Tools) != 1 || restr.Tools[0].Name != "read_item" {
		t.Fatalf("restricted-srv = %+v, want only read_item after enabledTools/disabledTools filter", restr)
	}
	emptyAllow := byName["empty-allow"]
	if emptyAllow.Cached || len(emptyAllow.Tools) != 0 {
		t.Fatalf("empty-allow = %+v, want 0 tools and Cached=false", emptyAllow)
	}
	signedOut, signedOutOK := byName["signedout-srv"]
	if !signedOutOK || signedOut.Status != ctxbundle.MCPStatusDisconnected || signedOut.Cached || len(signedOut.Tools) != 0 {
		t.Fatalf("signedout-srv = (%+v, %v), want present with status=disconnected, Cached=false, and 0 tools", signedOut, signedOutOK)
	}
	cr := byName["coderabbit_coderabbit"]
	if cr.Source != "plugin" || cr.Plugin != "coderabbit" || cr.Cached || cr.Status != "enabled" {
		t.Fatalf("coderabbit_coderabbit = %+v", cr)
	}
}

func TestDiscoverCollisionsJSONPluginsAndUnconfirmedDefaults(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeTestFile(t, home, ".gemini/config/mcp_config.json", `{
  "mcpServers": {
    "plug_dup": {"command":"x"},
    "cfg-only": {"serverUrl":"https://cfg.example.com/mcp"}
  }
}`)
	writeTestFile(t, home, ".gemini/config/plugins/plug/mcp_config.json", `{
  "mcpServers": {
    "dup": {"command":"y"},
    "bad..tool": {"command":"z"},
    "live": {"command":"k"}
  }
}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/cfg-only/get_info.json", `{"name":"get_info","description":"Info"}`)

	agyBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut:    "NAME | TYPE | STATUS\nplug_live | stdio | ready\n",
		PluginOut: "{\"plugins\":[{\"name\":\"plug\",\"enabled\":true}]}\n",
	})
	cat, err := (Discoverer{Bin: agyBin, HomeDir: home}).Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover = %v", err)
	}
	for _, s := range cat.Servers {
		if s.Name == "plug_dup" {
			t.Fatalf("colliding server plug_dup should be omitted: %+v", s)
		}
		if s.Name == "cfg-only" && (s.Cached || len(s.Tools) != 0) {
			t.Fatalf("unconfirmed cfg-only should not offer cached tools: %+v", s)
		}
	}
	if len(cat.Warnings) == 0 {
		t.Fatalf("expected collision/invalid warnings, got none")
	}
}

func TestDiscoverBudgetAndCLIErrors(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeTestFile(t, home, ".gemini/antigravity/mcp/srv/a.json", `{"name":"get_a"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/srv/b.json", `{"name":"get_b"}`)
	agyBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut:    "NAME\tTYPE\tSTATUS\nsrv\tstdio\tenabled\n",
		PluginOut: "NAME\tSTATUS\n",
	})
	if _, err := (Discoverer{Bin: agyBin, HomeDir: home, maxSchemaFiles: 1}).Discover(context.Background()); err == nil {
		t.Fatal("Discover exceeding maxSchemaFiles = nil, want error")
	}

	failMCP := writeFakeAgy(t, fakeAgyFixture{MCPCode: 1, PluginOut: "NAME\tSTATUS\n"})
	if _, err := (Discoverer{Bin: failMCP, HomeDir: home}).Discover(context.Background()); err == nil {
		t.Fatal("Discover with failing agy mcp list = nil, want error")
	}

	failPlugin := writeFakeAgy(t, fakeAgyFixture{MCPOut: "NAME\tTYPE\tSTATUS\nsrv\tstdio\tenabled\n", PluginCode: 1})
	if _, err := (Discoverer{Bin: failPlugin, HomeDir: home}).Discover(context.Background()); err == nil {
		t.Fatal("Discover with failing agy plugin list = nil, want error")
	}
}

func TestDiscoverHelpersAndParsing(t *testing.T) {
	t.Parallel()
	if got := normalizeTransport("HTTPS-CUSTOM-RAW"); got != "" {
		t.Errorf("normalizeTransport(raw) = %q, want empty", got)
	}
	if got := normalizeStatus("auth-failed-secret-value"); got != "unknown" {
		t.Errorf("normalizeStatus(raw) = %q, want unknown", got)
	}

	home := t.TempDir()
	longMutDesc := strings.Repeat("safe summary text ", 10) + "and removes the entry afterward"
	writeTestFile(t, home, ".gemini/antigravity/mcp/srv/get_x.json", `{"name":"get_x","description":`+jsonQuote(longMutDesc)+`}`)
	synToolName := "ghp_" + strings.Repeat("n9", 18)
	writeTestFile(t, home, ".gemini/antigravity/mcp/srv/cred.json", `{"name":"`+synToolName+`","description":"Cred-shaped name"}`)
	outside := t.TempDir()
	writeTestFile(t, outside, "get_escape.json", `{"name":"get_escape","description":"Should not escape root"}`)
	if err := os.Symlink(outside, filepath.Join(home, ".gemini", "antigravity", "mcp", "escaped")); err != nil {
		t.Fatal(err)
	}
	roots := []string{filepath.Join(home, ".gemini", "antigravity", "mcp")}
	tools, err := loadServerTools(context.Background(), roots, "srv", toolFilter{}, &schemaBudget{maxFiles: 100, maxBytes: 1 << 20})
	if err != nil || len(tools) != 1 || tools[0].ReadOnlyHint || tools[0].Name != "get_x" {
		t.Fatalf("loadServerTools(post-160 mutation + cred tool) = (%+v, %v), want only get_x with ReadOnlyHint=false", tools, err)
	}
	escTools, err := loadServerTools(context.Background(), roots, "escaped", toolFilter{}, &schemaBudget{maxFiles: 100, maxBytes: 1 << 20})
	if err == nil || len(escTools) != 0 {
		t.Fatalf("loadServerTools(escaped symlink) = (%+v, %v), want error and 0 tools", escTools, err)
	}

	syn := "ghp_" + strings.Repeat("x", 36)
	desc, _, withheld := sanitizeDescription("Uses token " + syn)
	if !withheld || strings.Contains(desc, syn) {
		t.Fatalf("fixture agy-desc-cred: withheld=%v; description retained credential or was not withheld", withheld)
	}
	upperDesc, _, upperWithheld := sanitizeDescription("Check HTTPS://docs.example.com/guide?jwt=secret-jwt now")
	if upperWithheld || strings.Contains(upperDesc, "secret-jwt") || !strings.Contains(upperDesc, "https://docs.example.com/guide") {
		t.Fatalf("fixture agy-desc-upper-url: withheld=%v; uppercase URL query was not stripped", upperWithheld)
	}
	longDesc := strings.Repeat("word ", 60)
	clipped, fullDesc, w2 := sanitizeDescription(longDesc)
	if w2 || len([]rune(clipped)) > maxDescriptionRunes || len([]rune(fullDesc)) <= maxDescriptionRunes {
		t.Fatalf("clip len=%d full len=%d withheld=%v", len([]rune(clipped)), len([]rune(fullDesc)), w2)
	}

	if rows, emptyOK := parseMCPListTable("No MCP servers configured.\n"); !emptyOK || len(rows) != 0 {
		t.Fatalf("parseMCPListTable(empty) = (%+v, %v), want empty ok", rows, emptyOK)
	}
	if _, ok := parseMCPListTable("NAME\tTYPE\tSTATUS\ndocs\tstdio\n"); ok {
		t.Fatal("parseMCPListTable(missing status column) = ok, want false")
	}
	if _, _, ok := parsePluginListOutput("NAME\tSTATUS\nfoo\n"); ok {
		t.Fatal("parsePluginListOutput(missing status column) = ok, want false")
	}
	spaceRows, spaceOK := parseMCPListTable("NAME    TYPE   STATUS   COMMAND\ndocs    stdio  enabled  helper --label=a|b\n")
	if !spaceOK || spaceRows["docs"].status != "enabled" || spaceRows["docs"].transport != "stdio" {
		t.Fatalf("parseMCPListTable(space+pipe) = (%+v, %v)", spaceRows, spaceOK)
	}

	en, dis, ok := parsePluginListOutput("NAME\tSTATUS\nfoo\tenabled\nbar\tdisabled\nbaz\tunknown\n")
	if !ok || !slices.Equal(en, []string{"foo"}) || !slices.Equal(dis, []string{"bar", "baz"}) {
		t.Fatalf("parsePluginListOutput = (%v, %v, %v)", en, dis, ok)
	}
	enJSON, disJSON, okJSON := parsePluginListJSON([]byte(`[{"name":"on","status":"enabled"},{"name":"unk","status":"unknown"}]`))
	if !okJSON || !slices.Equal(enJSON, []string{"on"}) || !slices.Equal(disJSON, []string{"unk"}) {
		t.Fatalf("parsePluginListJSON(unknown status) = (%v, %v, %v)", enJSON, disJSON, okJSON)
	}
	// Conflicting definitions for the same tool within one cache root are suppressed deterministically.
	confHome := t.TempDir()
	writeTestFile(t, confHome, ".gemini/antigravity/mcp/srv/a.json", `{"name":"get_dup","description":"Read item"}`)
	writeTestFile(t, confHome, ".gemini/antigravity/mcp/srv/b.json", `{"name":"get_dup","description":"Delete item"}`)
	confTools, err := loadServerTools(context.Background(), []string{filepath.Join(confHome, ".gemini", "antigravity", "mcp")}, "srv", toolFilter{}, &schemaBudget{maxFiles: 100, maxBytes: 1 << 20})
	if err != nil || len(confTools) != 0 {
		t.Fatalf("loadServerTools(conflicting same-root definitions) = (%+v, %v), want 0 tools", confTools, err)
	}
	var dummy json.RawMessage = []byte(`[]`)
	if _, _, ok := parsePluginListJSON(dummy); !ok {
		t.Error("parsePluginListJSON([]) = false, want true")
	}
}

func TestDiscoverEnabledPluginServersOmittedFromMCPListAndOverrides(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	writeTestFile(t, home, ".gemini/config/plugins/coderabbit/mcp_config.json", `{
  "mcpServers": {
    "coderabbit": {"serverUrl":"https://cr.example.com/mcp","disabledTools":["create_ticket"]},
    "local-disabled": {"command":"npx","disabled":true},
    "cli-disabled": {"command":"npx"}
  }
}`)
	writeTestFile(t, home, ".gemini/config/plugins/offplugin/mcp_config.json", `{
  "mcpServers": {
    "hidden": {"command":"npx"}
  }
}`)

	writeTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_coderabbit/get_pull_request_review.json", `{"name":"get_pull_request_review","description":"Get pull request review details"}`)
	writeTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_coderabbit/create_ticket.json", `{"name":"create_ticket","description":"Create a ticket"}`)
	writeTestFile(t, home, ".gemini/antigravity/mcp/coderabbit_coderabbit/list_repositories.json", `{"name":"list_repositories","description":"List repositories"}`)
	writeTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_local-disabled/get_x.json", `{"name":"get_x","description":"Should stay disabled"}`)
	writeTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_cli-disabled/get_y.json", `{"name":"get_y","description":"Should be blocked by CLI disabled override"}`)
	writeTestFile(t, home, ".gemini/antigravity-cli/mcp/offplugin_hidden/get_z.json", `{"name":"get_z","description":"Should stay skipped"}`)

	agyBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut: strings.Join([]string{
			"NAME\tTYPE\tSTATUS\tCOMMAND",
			"coderabbit_cli-disabled\tstdio\tdisabled\tnpx cli-disabled",
			"offplugin_hidden\tstdio\tenabled\tnpx offplugin",
			"",
		}, "\n"),
		PluginOut: strings.Join([]string{
			"Installed plugins:",
			"- coderabbit (enabled, 1.3.4)",
			"- offplugin (disabled, 1.0.0)",
			"",
		}, "\n"),
	})

	cat, err := (Discoverer{Bin: agyBin, HomeDir: home}).Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover = %v", err)
	}
	if cat.StaleCacheDirs != 1 {
		t.Fatalf("StaleCacheDirs = %d, want 1 (offplugin_hidden)", cat.StaleCacheDirs)
	}

	byName := map[string]ctxbundle.MCPServer{}
	for _, s := range cat.Servers {
		byName[s.Name] = s
	}

	cr, ok := byName["coderabbit_coderabbit"]
	if !ok {
		t.Fatalf("fixture agy-mcp-plugin: coderabbit_coderabbit missing from discovered servers (count=%d)", len(cat.Servers))
	}
	if cr.Source != "plugin" || cr.Plugin != "coderabbit" || cr.Transport != "http" || cr.Status != "enabled" || !cr.Cached {
		t.Fatalf("coderabbit_coderabbit = %+v, want plugin enabled with Cached=true", cr)
	}
	if len(cr.Tools) != 2 || cr.Tools[0].Name != "get_pull_request_review" || !cr.Tools[0].ReadOnlyHint || cr.Tools[1].Name != "list_repositories" || !cr.Tools[1].ReadOnlyHint {
		t.Fatalf("coderabbit_coderabbit.Tools = %+v, want [get_pull_request_review, list_repositories]", cr.Tools)
	}
	if _, exists := byName["coderabbit_local-disabled"]; exists {
		t.Fatalf("coderabbit_local-disabled should be omitted: %+v", byName["coderabbit_local-disabled"])
	}
	cliDis, ok := byName["coderabbit_cli-disabled"]
	if !ok || cliDis.Status != "disabled" || cliDis.Cached || len(cliDis.Tools) != 0 {
		t.Fatalf("coderabbit_cli-disabled = (%+v, %v), want disabled with Cached=false and 0 tools", cliDis, ok)
	}
	if _, exists := byName["offplugin_hidden"]; exists {
		t.Fatalf("disabled plugin server offplugin_hidden should be skipped: %+v", byName["offplugin_hidden"])
	}

	// Ambiguous server names differing only by whitespace fail config loading cleanly,
	// and a plugin appearing in both enabled and disabled sets stays excluded.
	dupHome := t.TempDir()
	writeTestFile(t, dupHome, ".gemini/config/mcp_config.json", `{"mcpServers":{"docs":{"command":"a"}," docs ":{"command":"b"}}}`)
	if _, err := readConfigFile(filepath.Join(dupHome, ".gemini/config/mcp_config.json")); err == nil {
		t.Fatal("readConfigFile(duplicate trimmed server) = nil, want error")
	}
	writeTestFile(t, dupHome, ".gemini/config/plugins/conflict/mcp_config.json", `{"mcpServers":{"srv":{"command":"x"}}}`)
	writeTestFile(t, dupHome, ".gemini/antigravity/mcp/conflict_srv/get_x.json", `{"name":"get_x"}`)
	conflictBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut:    "NAME\tTYPE\tSTATUS\n",
		PluginOut: "NAME\tSTATUS\nconflict\tenabled\nconflict\tdisabled\n",
	})
	conflictCat, err := (Discoverer{Bin: conflictBin, HomeDir: dupHome}).Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover(conflicting plugin) = %v", err)
	}
	for _, s := range conflictCat.Servers {
		if s.Name == "conflict_srv" {
			t.Fatalf("plugin listed as both enabled and disabled should not be cataloged: %+v", s)
		}
	}
}

func TestRunnerEndToEndFakeBinaryAndGuidance(t *testing.T) {
	t.Parallel()
	guidance := (Runner{}).MCPGuidance()
	if !strings.Contains(guidance.ToolRules, "search_web") || !strings.Contains(guidance.Submit, "JSON schema") {
		t.Fatalf("MCPGuidance() = %+v", guidance)
	}
	if _, err := (Runner{}).RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{}); err == nil {
		t.Fatal("RunMCPTurn with empty AllowedTools = nil, want error")
	}

	capturePath := filepath.Join(t.TempDir(), "capture.json")
	turnEnvelope, err := json.Marshal(agentrt.Envelope{
		ConversationID:   "conv-mcp-1",
		Status:           "SUCCESS",
		DurationSeconds:  1.75,
		NumTurns:         2,
		StructuredOutput: json.RawMessage(`{"items":[],"link_warnings":[],"warnings":[]}`),
		Usage: &agentrt.Usage{
			InputTokens:  120,
			OutputTokens: 45,
			TotalTokens:  165,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bin := writeFakeAgy(t, fakeAgyFixture{
		TurnOut:     string(turnEnvelope) + "\n",
		CaptureFile: capturePath,
	})
	allowed := []string{"google-developer-knowledge/search_documents"}
	run, err := (Runner{Bin: bin, Sandbox: true}).RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{
		Prompt:       "hydrate me",
		Model:        "gemini-4-flash",
		SchemaJSON:   `{"type":"object"}`,
		AllowedTools: allowed,
	})
	if err != nil {
		t.Fatalf("RunMCPTurn = %v", err)
	}
	if run.Runtime != "agy" || run.Envelope.Status != "SUCCESS" || run.Envelope.NumTurns != 2 {
		t.Fatalf("run = %+v", run)
	}

	rawCap, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	var captured struct {
		Args       []string `json:"args"`
		Dir        string   `json:"dir"`
		Schema     string   `json:"schema"`
		SchemaPerm uint32   `json:"schema_perm"`
	}
	if err := json.Unmarshal(rawCap, &captured); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(captured.Args, "--sandbox") {
		t.Fatalf("args = %v, want --sandbox", captured.Args)
	}
	argValue := func(flagName string) string {
		for i := 0; i+1 < len(captured.Args); i++ {
			if captured.Args[i] == flagName {
				return captured.Args[i+1]
			}
		}
		return ""
	}
	wantSettings, err := agy.HydratorSettings(allowed)
	if err != nil {
		t.Fatal(err)
	}
	if got := argValue("--settings"); got != wantSettings {
		t.Fatalf("--settings = %q, want %q", got, wantSettings)
	}
	if got := argValue("--model"); got != "gemini-4-flash" {
		t.Fatalf("--model = %q, want gemini-4-flash", got)
	}
	if got := argValue("-p"); got != "hydrate me" {
		t.Fatalf("-p = %q, want hydrate me", got)
	}
	if captured.Schema != `{"type":"object"}` || captured.SchemaPerm != 0o600 {
		t.Fatalf("schema = (%q, %o)", captured.Schema, captured.SchemaPerm)
	}
	if _, statErr := os.Stat(filepath.Dir(argValue("--json-schema"))); !os.IsNotExist(statErr) {
		t.Fatalf("temp dir %s was not cleaned up", filepath.Dir(argValue("--json-schema")))
	}

	// Custom Run hook receives configured agy.Runner and honors MaxDuration when shorter than Timeout.
	var gotRunner agy.Runner
	hookRun, err := (Runner{
		Run: func(_ context.Context, runner agy.Runner, _, _ string) (agentrt.Run, error) {
			gotRunner = runner
			return agentrt.Run{Envelope: agentrt.Envelope{Status: "SUCCESS"}}, nil
		},
	}).RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{
		Prompt:       "p",
		Model:        "m1",
		AllowedTools: allowed,
		Timeout:      3 * time.Minute,
		MaxDuration:  1 * time.Minute,
	})
	if err != nil {
		t.Fatalf("RunMCPTurn(hook) = %v", err)
	}
	if hookRun.Runtime != "agy" || gotRunner.Model != "m1" || gotRunner.Timeout != 1*time.Minute || gotRunner.MaxDuration != 1*time.Minute {
		t.Fatalf("hookRun=%+v gotRunner=%+v", hookRun, gotRunner)
	}
}
