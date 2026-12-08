package hydrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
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
	MarkerDir   string `json:"marker_dir,omitempty"`
	Entered     string `json:"entered,omitempty"`
	Hold        string `json:"hold,omitempty"`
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
		if fix.MarkerDir != "" {
			inFlight := filepath.Join(fix.MarkerDir, "in-flight")
			f, oerr := os.OpenFile(inFlight, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if oerr != nil {
				fmt.Fprintln(os.Stderr, "OVERLAPPING DISCOVERY")
				return 9
			}
			_ = f.Close()
			defer func() { _ = os.Remove(inFlight) }()
			if fix.Entered != "" {
				_ = os.WriteFile(fix.Entered, []byte("entered"), 0o600)
			}
			if fix.Hold != "" {
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					if _, serr := os.Stat(fix.Hold); serr != nil {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
		}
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

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func writeMCPTestFile(t *testing.T, root, rel, body string) string {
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

func TestSyncMCPDiscoversStandalonePluginsSchemasAndDiscardsSecrets(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	ownDir := t.TempDir()
	secretCLI := "ghp_" + strings.Repeat("a1B2", 9)
	secretURL := "https://alice:topsecret@api.example.com/mcp?token=leak"
	secretCfg := "Bearer super-secret-cfg-token"

	writeMCPTestFile(t, home, ".gemini/config/mcp_config.json", `{
  "mcpServers": {
    "google-developer-knowledge": {"command":"npx","args":["-y","gdk"],"env":{"API_KEY":"`+secretCfg+`"}},
    "disabled-srv": {"command":"npx","disabled":true},
    "restricted-srv": {"command":"npx","enabledTools":["read_item","write_item"],"disabledTools":["write_item"]},
    "empty-allow": {"command":"npx","enabledTools":[]}
  }
}`)
	writeMCPTestFile(t, home, ".gemini/config/plugins/coderabbit/mcp_config.json", `{
  "mcpServers": {
    "coderabbit": {"serverUrl":"https://u:pw@cr.example.com/mcp"},
    "disabled-sub": {"command":"x","enabled":false}
  }
}`)
	writeMCPTestFile(t, home, ".gemini/config/plugins/offplugin/mcp_config.json", `{
  "mcpServers": {"hidden": {"command":"x"}}
}`)

	// Schemas across CLI and IDE roots, plus stale dirs and secret in tool description.
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/google-developer-knowledge/search_documents.json", `{"name":"search_documents","description":"Search https://docs.example.com/guide?jwt=secret-jwt docs"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/google-developer-knowledge/delete_entry.json", `{"name":"delete_entry","description":"Delete entry permanently"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/restricted-srv/read_item.json", `{"name":"read_item","description":"Read an item"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/restricted-srv/write_item.json", `{"name":"write_item","description":"Write an item"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/restricted-srv/other_item.json", `{"name":"other_item","description":"Unlisted item"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/empty-allow/get_zero.json", `{"name":"get_zero","description":"Hidden by empty enabledTools"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/signedout-srv/get_secret.json", `{"name":"get_secret","description":"Should not appear"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/StitchMCP/stale.json", `{"name":"stale"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity-cli/mcp/StitchMCP/stale2.json", `{"name":"stale2"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity-cli/mcp/legacy_old/old.json", `{"name":"old"}`)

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
	catPath := MCPCatalogPath(ownDir)
	d := MCPDiscoverer{
		Bin:     agyBin,
		HomeDir: home,
		Now:     func() time.Time { return fixedNow },
	}
	cat, err := d.Sync(context.Background(), catPath)
	if err != nil {
		t.Fatalf("Sync = %v", err)
	}
	if cat.StaleCacheDirs != 3 { // StitchMCP (deduped across both roots), legacy_old, signedout-srv? Wait: signedout-srv is CLI row so known; StitchMCP + legacy_old = 2!
		t.Logf("StaleCacheDirs=%d Servers=%+v", cat.StaleCacheDirs, cat.Servers)
	}
	if cat.StaleCacheDirs != 2 {
		t.Fatalf("StaleCacheDirs = %d, want 2 (StitchMCP deduped + legacy_old)", cat.StaleCacheDirs)
	}

	raw, err := os.ReadFile(catPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(catPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("catalog mode = %v, %v; want 0600", info, err)
	}
	for _, secret := range []string{secretCLI, secretURL, secretCfg, "topsecret", "super-secret", "jwt=secret-jwt"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("persisted catalog leaked secret %q:\n%s", secret, raw)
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
	signedOut := byName["signedout-srv"]
	if signedOut.Cached || len(signedOut.Tools) != 0 {
		t.Fatalf("signedout-srv = %+v, want Cached=false and no tools offered", signedOut)
	}
	cr := byName["coderabbit_coderabbit"]
	if cr.Source != "plugin" || cr.Plugin != "coderabbit" || cr.Cached || cr.Status != "enabled" {
		t.Fatalf("coderabbit_coderabbit = %+v", cr)
	}

	loaded, ok, err := LoadMCPCatalog(catPath)
	if err != nil || !ok || len(loaded.Servers) != len(cat.Servers) {
		t.Fatalf("LoadMCPCatalog = (%+v, %v, %v)", loaded, ok, err)
	}
}

func TestDiscoverCollisionsJSONPluginsAndUnconfirmedDefaults(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	// Standalone and plugin define the same <plugin>_<server> name -> collide and omit both.
	writeMCPTestFile(t, home, ".gemini/config/mcp_config.json", `{
  "mcpServers": {
    "plug_dup": {"command":"x"},
    "cfg-only": {"serverUrl":"https://cfg.example.com/mcp"}
  }
}`)
	writeMCPTestFile(t, home, ".gemini/config/plugins/plug/mcp_config.json", `{
  "mcpServers": {
    "dup": {"command":"y"},
    "bad..tool": {"command":"z"},
    "live": {"command":"k"}
  }
}`)
	// Even with cached schema, cfg-only (no CLI confirmation -> status "unknown") must not offer tools.
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/cfg-only/get_info.json", `{"name":"get_info","description":"Info"}`)

	agyBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut:    "NAME | TYPE | STATUS\nplug_live | stdio | ready\n",
		PluginOut: "{\"plugins\":[{\"name\":\"plug\",\"enabled\":true}]}\n",
	})
	cat, err := (MCPDiscoverer{Bin: agyBin, HomeDir: home}).Discover(context.Background())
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

func TestSyncSerializesConcurrentRunsAndPreservesExistingOnError(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	ownDir := t.TempDir()
	catPath := MCPCatalogPath(ownDir)
	existing := ctxbundle.MCPCatalog{
		Version: 1,
		Servers: []ctxbundle.MCPServer{{Name: "keep-me", Source: "standalone", Status: "enabled"}},
	}
	if err := SaveMCPCatalog(catPath, existing); err != nil {
		t.Fatal(err)
	}

	// Oversized schema budget aborts Sync before overwriting existing catalog.
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/a.json", `{"name":"get_a"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/b.json", `{"name":"get_b"}`)
	agyBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut:    "NAME\tTYPE\tSTATUS\nsrv\tstdio\tenabled\n",
		PluginOut: "NAME\tSTATUS\n",
	})
	if _, err := (MCPDiscoverer{Bin: agyBin, HomeDir: home, maxSchemaFiles: 1}).Sync(context.Background(), catPath); err == nil {
		t.Fatal("Sync exceeding maxSchemaFiles = nil, want error")
	}
	got, ok, err := LoadMCPCatalog(catPath)
	if err != nil || !ok || len(got.Servers) != 1 || got.Servers[0].Name != "keep-me" {
		t.Fatalf("existing catalog not preserved after error: (%+v, %v, %v)", got, ok, err)
	}

	// Concurrent Sync calls serialize through the lock without overlapping discovery.
	activeDir := filepath.Join(t.TempDir(), "occupancy")
	if err := os.MkdirAll(activeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	entered := filepath.Join(activeDir, "entered")
	hold := filepath.Join(activeDir, "hold")
	if err := os.WriteFile(hold, []byte("hold"), 0o600); err != nil {
		t.Fatal(err)
	}
	syncBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut:    "NAME\tTYPE\tSTATUS\nsrv\tstdio\tenabled\n",
		PluginOut: "NAME\tSTATUS\n",
		MarkerDir: activeDir,
		Entered:   entered,
		Hold:      hold,
	})
	var wg sync.WaitGroup
	firstDone := make(chan error, 1)
	secondDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, serr := (MCPDiscoverer{Bin: syncBin, HomeDir: home}).Sync(context.Background(), catPath)
		firstDone <- serr
	}()
	deadline := time.Now().Add(5 * time.Second)
	enteredOK := false
	for time.Now().Before(deadline) {
		if _, serr := os.Stat(entered); serr == nil {
			enteredOK = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !enteredOK {
		t.Fatal("timed out waiting for first Sync to enter discovery")
	}
	if _, lerr := lock.Acquire(ownDir, "hydrator-mcp"); !errors.Is(lerr, lock.ErrBusy) {
		t.Fatalf("lock.Acquire during active Sync = %v, want ErrBusy", lerr)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, serr := (MCPDiscoverer{Bin: syncBin, HomeDir: home}).Sync(context.Background(), catPath)
		secondDone <- serr
	}()
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if serr := <-firstDone; serr != nil {
		t.Fatalf("first concurrent Sync = %v", serr)
	}
	if serr := <-secondDone; serr != nil {
		t.Fatalf("second concurrent Sync = %v", serr)
	}
	rel, lerr := lock.Acquire(ownDir, "hydrator-mcp")
	if lerr != nil {
		t.Fatalf("lock.Acquire after Sync completed = %v, want unlocked", lerr)
	}
	rel()

	// Failed `agy mcp list` (with plugin discovery succeeding) aborts Sync and preserves the last known good catalog.
	failBin := writeFakeAgy(t, fakeAgyFixture{
		MCPCode:   1,
		PluginOut: "NAME\tSTATUS\n",
	})
	if _, err := (MCPDiscoverer{Bin: failBin, HomeDir: home}).Sync(context.Background(), catPath); err == nil {
		t.Fatal("Sync with failing agy mcp list = nil, want error")
	}
	preservedAfterMCP, ok, err := LoadMCPCatalog(catPath)
	if err != nil || !ok || len(preservedAfterMCP.Servers) != 1 || preservedAfterMCP.Servers[0].Name != "srv" {
		t.Fatalf("catalog after failed agy mcp list = (%+v, %v, %v), want preserved srv", preservedAfterMCP, ok, err)
	}
	// Failed `agy plugin list` also aborts Sync and preserves the last known good catalog.
	failPluginBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut:     "NAME\tTYPE\tSTATUS\nsrv\tstdio\tenabled\n",
		PluginCode: 1,
	})
	if _, err := (MCPDiscoverer{Bin: failPluginBin, HomeDir: home}).Sync(context.Background(), catPath); err == nil {
		t.Fatal("Sync with failing agy plugin list = nil, want error")
	}
	preserved, ok, err := LoadMCPCatalog(catPath)
	if err != nil || !ok || len(preserved.Servers) != 1 || preserved.Servers[0].Name != "srv" {
		t.Fatalf("catalog after failed discovery = (%+v, %v, %v), want preserved srv", preserved, ok, err)
	}
}

func TestClassifyReadOnlyHintAndCatalogHelpers(t *testing.T) {
	t.Parallel()
	if !ClassifyReadOnlyHint("search_documents", "Search developer docs with JSON output") {
		t.Error("expected search_documents to be read-only hint (output should not false-positive as put)")
	}
	if !ClassifyReadOnlyHint("get_dataset", "Returns the dataset") {
		t.Error("expected get_dataset to remain read-only hint (dataset should not false-positive as set)")
	}
	if !ClassifyReadOnlyHint("get_asset_info", "Returns asset information") {
		t.Error("expected get_asset_info to remain read-only hint (asset_ should not false-positive as set_)")
	}
	for _, roName := range []string{"query_entries", "fetch_doc", "find_issues", "inspect_schema", "show_table", "view_logs"} {
		if !ClassifyReadOnlyHint(roName, "Read-only lookup") {
			t.Errorf("ClassifyReadOnlyHint(%q) = false, want true", roName)
		}
	}
	for _, tc := range []struct{ name, desc string }{
		{"create_ticket", "Create a ticket"},
		{"get_and_update", "Update state"},
		{"get_and_set_status", "Returns status after change"},
		{"get_record", "May write audit logs"},
		{"get_record", "Sets the record status"},
		{"get_report", "Runs a migration"},
		{"get_item", "Returns the record and removes it"},
		{"get_doc", strings.Repeat("a ", 100) + "then drops the cache"},
		{"custom_tool", "Read records"},
		{"", "nothing"},
	} {
		if ClassifyReadOnlyHint(tc.name, tc.desc) {
			t.Errorf("ClassifyReadOnlyHint(%q, %q) = true, want false", tc.name, tc.desc)
		}
	}

	// Closed-set status and transport normalization never leaks raw CLI cells.
	if got := normalizeTransport("HTTPS-CUSTOM-RAW"); got != "" {
		t.Errorf("normalizeTransport(raw) = %q, want empty", got)
	}
	if got := normalizeStatus("auth-failed-secret-value"); got != "unknown" {
		t.Errorf("normalizeStatus(raw) = %q, want unknown", got)
	}

	// Long descriptions with a mutation after rune 160 yield ReadOnlyHint=false during schema loading,
	// while standard MCP annotations.readOnlyHint=true promotes non-prefixed tools unless destructiveHint=true.
	home := t.TempDir()
	longMutDesc := strings.Repeat("safe summary text ", 10) + "and removes the entry afterward"
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/get_x.json", `{"name":"get_x","description":`+strconvQuote(longMutDesc)+`}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/custom_lookup.json", `{"name":"custom_lookup","description":"Custom lookup","annotations":{"readOnlyHint":true}}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/get_danger.json", `{"name":"get_danger","description":"Looks read-only","annotations":{"readOnlyHint":true,"destructiveHint":true}}`)
	synToolName := "ghp_" + strings.Repeat("n9", 18)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/cred.json", `{"name":"`+synToolName+`","description":"Cred-shaped name"}`)
	outside := t.TempDir()
	writeMCPTestFile(t, outside, "get_escape.json", `{"name":"get_escape","description":"Should not escape root"}`)
	if err := os.Symlink(outside, filepath.Join(home, ".gemini", "antigravity", "mcp", "escaped")); err != nil {
		t.Fatal(err)
	}
	roots := []string{filepath.Join(home, ".gemini", "antigravity", "mcp")}
	tools, err := loadServerTools(context.Background(), roots, "srv", mcpToolFilter{}, &mcpSchemaBudget{maxFiles: 100, maxBytes: 1 << 20})
	if err != nil || len(tools) != 3 {
		t.Fatalf("loadServerTools = (%+v, %v), want 3 tools", tools, err)
	}
	byTool := map[string]bool{}
	for _, tl := range tools {
		byTool[tl.Name] = tl.ReadOnlyHint
	}
	if byTool["get_x"] || !byTool["custom_lookup"] || byTool["get_danger"] {
		t.Fatalf("tool ReadOnlyHint map = %v, want get_x=false, custom_lookup=true, get_danger=false", byTool)
	}
	escTools, err := loadServerTools(context.Background(), roots, "escaped", mcpToolFilter{}, &mcpSchemaBudget{maxFiles: 100, maxBytes: 1 << 20})
	if err == nil || len(escTools) != 0 {
		t.Fatalf("loadServerTools(escaped symlink) = (%+v, %v), want error and 0 tools", escTools, err)
	}

	if _, _, err := LoadMCPCatalog(""); err == nil {
		t.Error("LoadMCPCatalog empty = nil, want error")
	}
	if _, ok, err := LoadMCPCatalog(filepath.Join(t.TempDir(), "missing.json")); err != nil || ok {
		t.Fatalf("LoadMCPCatalog missing = (%v, %v), want (false, nil)", ok, err)
	}
	if err := SaveMCPCatalog("", ctxbundle.MCPCatalog{}); err == nil {
		t.Error("SaveMCPCatalog empty = nil, want error")
	}

	// Test description credential redaction, case-insensitive URL query stripping, and clipping.
	syn := "ghp_" + strings.Repeat("x", 36)
	desc, _, withheld := sanitizeMCPDescription("Uses token " + syn)
	if !withheld || strings.Contains(desc, syn) {
		t.Fatalf("sanitizeMCPDescription leaked token: (%q, %v)", desc, withheld)
	}
	upperDesc, _, upperWithheld := sanitizeMCPDescription("Check HTTPS://docs.example.com/guide?jwt=secret-jwt now")
	if upperWithheld || strings.Contains(upperDesc, "secret-jwt") || !strings.Contains(upperDesc, "https://docs.example.com/guide") {
		t.Fatalf("sanitizeMCPDescription uppercase scheme = (%q, %v), want stripped query", upperDesc, upperWithheld)
	}
	longDesc := strings.Repeat("word ", 60)
	clipped, fullDesc, w2 := sanitizeMCPDescription(longDesc)
	if w2 || len([]rune(clipped)) > maxMCPDescriptionRunes || len([]rune(fullDesc)) <= maxMCPDescriptionRunes {
		t.Fatalf("clip len=%d full len=%d withheld=%v", len([]rune(clipped)), len([]rune(fullDesc)), w2)
	}

	// Empty server list output and space-aligned rows containing pipes in ignored columns.
	if rows, emptyOK := parseMCPListTable("No MCP servers configured.\n"); !emptyOK || len(rows) != 0 {
		t.Fatalf("parseMCPListTable(empty) = (%+v, %v), want empty ok", rows, emptyOK)
	}
	spaceRows, spaceOK := parseMCPListTable("NAME    TYPE   STATUS   COMMAND\ndocs    stdio  enabled  helper --label=a|b\n")
	if !spaceOK || spaceRows["docs"].status != "enabled" || spaceRows["docs"].transport != "stdio" {
		t.Fatalf("parseMCPListTable(space+pipe) = (%+v, %v)", spaceRows, spaceOK)
	}

	// Parse plugin table fallback + JSON edge cases.
	en, dis, ok := parsePluginListOutput("NAME\tSTATUS\nfoo\tenabled\nbar\tdisabled\n")
	if !ok || len(en) != 1 || en[0] != "foo" || len(dis) != 1 || dis[0] != "bar" {
		t.Fatalf("parsePluginListOutput = (%v, %v, %v)", en, dis, ok)
	}
	var dummy json.RawMessage = []byte(`[]`)
	if _, _, ok := parsePluginListJSON(dummy); !ok {
		t.Error("parsePluginListJSON([]) = false, want true")
	}
}

func TestDiscoverEnabledPluginServersOmittedFromMCPListAndOverrides(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	writeMCPTestFile(t, home, ".gemini/config/plugins/coderabbit/mcp_config.json", `{
  "mcpServers": {
    "coderabbit": {"serverUrl":"https://cr.example.com/mcp","disabledTools":["create_ticket"]},
    "local-disabled": {"command":"npx","disabled":true},
    "cli-disabled": {"command":"npx"}
  }
}`)
	writeMCPTestFile(t, home, ".gemini/config/plugins/offplugin/mcp_config.json", `{
  "mcpServers": {
    "hidden": {"command":"npx"}
  }
}`)

	// Cached tool schemas under CLI and IDE roots for omitted enabled, locally disabled, CLI-disabled, and disabled plugin servers.
	writeMCPTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_coderabbit/get_pull_request_review.json", `{"name":"get_pull_request_review","description":"Get pull request review details"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_coderabbit/create_ticket.json", `{"name":"create_ticket","description":"Create a ticket"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/coderabbit_coderabbit/list_repositories.json", `{"name":"list_repositories","description":"List repositories"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_local-disabled/get_x.json", `{"name":"get_x","description":"Should stay disabled"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity-cli/mcp/coderabbit_cli-disabled/get_y.json", `{"name":"get_y","description":"Should be blocked by CLI disabled override"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity-cli/mcp/offplugin_hidden/get_z.json", `{"name":"get_z","description":"Should stay skipped"}`)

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

	cat, err := (MCPDiscoverer{Bin: agyBin, HomeDir: home}).Discover(context.Background())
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
		t.Fatalf("coderabbit_coderabbit missing from discovered servers: %+v", cat.Servers)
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
	if !ok {
		t.Fatalf("coderabbit_cli-disabled missing from discovered servers: %+v", cat.Servers)
	}
	if cliDis.Status != "disabled" || cliDis.Cached || len(cliDis.Tools) != 0 {
		t.Fatalf("coderabbit_cli-disabled = %+v, want disabled with Cached=false and 0 tools", cliDis)
	}

	if _, exists := byName["offplugin_hidden"]; exists {
		t.Fatalf("disabled plugin server offplugin_hidden should be skipped: %+v", byName["offplugin_hidden"])
	}
}

func TestParseMCPListTableAndPluginListOutput(t *testing.T) {
	t.Parallel()

	pipeTable := strings.Join([]string{
		"\x1b[1m| NAME | TRANSPORT | STATE | COMMAND |\x1b[0m",
		"|------+-----------+-------+---------|",
		"| docs | http | connected | curl -H secret |",
		"| issues | sse | unauthenticated | npx issues |",
		"| local | stdio | ready | bin --flag |",
		"| off | stdio | disabled | bin |",
		"| bad/name | stdio | enabled | ignored |",
		"",
	}, "\n")
	rows, ok := parseMCPListTable(pipeTable)
	if !ok {
		t.Fatal("parseMCPListTable(pipeTable) ok = false, want true")
	}
	if len(rows) != 4 {
		t.Fatalf("parseMCPListTable(pipeTable) len = %d (%+v), want 4", len(rows), rows)
	}
	if rows["docs"] != (cliMCPRow{transport: "http", status: ctxbundle.MCPStatusConnected}) {
		t.Errorf("rows[docs] = %+v, want http/connected", rows["docs"])
	}
	if rows["issues"] != (cliMCPRow{transport: "sse", status: ctxbundle.MCPStatusDisconnected}) {
		t.Errorf("rows[issues] = %+v, want sse/disconnected", rows["issues"])
	}
	if rows["local"] != (cliMCPRow{transport: "stdio", status: ctxbundle.MCPStatusEnabled}) {
		t.Errorf("rows[local] = %+v, want stdio/enabled", rows["local"])
	}
	if rows["off"] != (cliMCPRow{transport: "stdio", status: ctxbundle.MCPStatusDisabled}) {
		t.Errorf("rows[off] = %+v, want stdio/disabled", rows["off"])
	}
	if _, badOK := parseMCPListTable("no header here\njust text\n"); badOK {
		t.Error("parseMCPListTable(unrecognized) = true, want false")
	}

	if en, dis, emptyOK := parsePluginListOutput("No plugins installed.\n"); !emptyOK || len(en) != 0 || len(dis) != 0 {
		t.Fatalf("parsePluginListOutput(empty) = (%v, %v, %v), want empty ok", en, dis, emptyOK)
	}
	pipePlugins := "| PLUGIN | STATE |\n|--------+-------|\n| alpha | enabled |\n| beta | disabled |\n"
	en, dis, pOK := parsePluginListOutput(pipePlugins)
	if !pOK || !slices.Equal(en, []string{"alpha"}) || !slices.Equal(dis, []string{"beta"}) {
		t.Fatalf("parsePluginListOutput(pipe) = (%v, %v, %v), want ([alpha], [beta], true)", en, dis, pOK)
	}
	wrappedJSON := `{"plugins":[{"name":"one","enabled":true},{"name":"two","enabled":false},{"name":"three","status":"disabled"}]}`
	enJ, disJ, jOK := parsePluginListOutput(wrappedJSON)
	if !jOK || !slices.Equal(enJ, []string{"one"}) || !slices.Equal(disJ, []string{"three", "two"}) {
		t.Fatalf("parsePluginListOutput(json) = (%v, %v, %v), want ([one], [three two], true)", enJ, disJ, jOK)
	}
	if _, _, badPlugin := parsePluginListOutput("   \n"); badPlugin {
		t.Error("parsePluginListOutput(blank) = true, want false")
	}
	if _, _, badText := parsePluginListOutput("unrelated status message"); badText {
		t.Error("parsePluginListOutput(unrelated) = true, want false")
	}
}

func TestClassifyReadOnlyHintEdgeCases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		desc string
		want bool
	}{
		{name: "GET_ISSUE", desc: "Fetch issue details", want: true},
		{name: "describe_service", desc: "Describe service metadata", want: true},
		{name: "answer_query", desc: "Answer developer documentation questions", want: true},
		{name: "lookup_entry", desc: "Lookup catalog entry", want: true},
		{name: "read_document", desc: "Read document contents", want: true},
		{name: "get-and-delete", desc: "Read-only", want: false},
		{name: "list.modify", desc: "List entries", want: false},
		{name: "search_publish", desc: "Search docs", want: false},
		{name: "get_ticket", desc: "Assigns the ticket to a user", want: false},
		{name: "list_jobs", desc: "Cancels stalled jobs", want: false},
		{name: "view_thread", desc: "Reopens or resolves the thread", want: false},
		{name: "fetch_user", desc: "Modifies cached session", want: false},
	} {
		if got := ClassifyReadOnlyHint(tc.name, tc.desc); got != tc.want {
			t.Errorf("ClassifyReadOnlyHint(%q, %q) = %v, want %v", tc.name, tc.desc, got, tc.want)
		}
	}
}

func TestDiscoverSkipsPluginReportedBothEnabledAndDisabled(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeMCPTestFile(t, home, ".gemini/config/plugins/docs/mcp_config.json", `{
  "mcpServers": {"search": {"command":"npx"}}
}`)
	writeMCPTestFile(t, home, ".gemini/config/plugins/good/mcp_config.json", `{
  "mcpServers": {"read": {"command":"npx"}}
}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/docs_search/get_doc.json", `{"name":"get_doc","description":"Read doc"}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/good_read/get_item.json", `{"name":"get_item","description":"Read item"}`)

	agyBin := writeFakeAgy(t, fakeAgyFixture{
		MCPOut: "No MCP servers configured.\n",
		PluginOut: strings.Join([]string{
			"Installed plugins:",
			"- docs (enabled, 1.0.0)",
			"- docs (disabled, 1.0.0)",
			"- good (enabled, 1.0.0)",
			"",
		}, "\n"),
	})
	cat, err := (MCPDiscoverer{Bin: agyBin, HomeDir: home}).Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover = %v", err)
	}
	byName := map[string]ctxbundle.MCPServer{}
	for _, s := range cat.Servers {
		byName[s.Name] = s
	}
	if _, leaked := byName["docs_search"]; leaked {
		t.Fatalf("plugin reported both enabled and disabled must be skipped, got %+v", byName["docs_search"])
	}
	good, ok := byName["good_read"]
	if !ok || !good.Cached || len(good.Tools) != 1 || good.Tools[0].Name != "get_item" {
		t.Fatalf("enabled-only plugin server = (%+v, %v), want cached get_item", good, ok)
	}
}

func TestReadOneToolSchemaDestructiveHintWithoutReadOnlyHint(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/get_records.json", `{"name":"get_records","description":"Read records","annotations":{"destructiveHint":true}}`)
	writeMCPTestFile(t, home, ".gemini/antigravity/mcp/srv/get_safe.json", `{"name":"get_safe","description":"Read records","annotations":{"destructiveHint":false}}`)

	roots := []string{filepath.Join(home, ".gemini", "antigravity", "mcp")}
	tools, err := loadServerTools(context.Background(), roots, "srv", mcpToolFilter{}, &mcpSchemaBudget{maxFiles: 100, maxBytes: 1 << 20})
	if err != nil || len(tools) != 2 {
		t.Fatalf("loadServerTools = (%+v, %v), want 2 tools", tools, err)
	}
	byTool := map[string]bool{}
	for _, tl := range tools {
		byTool[tl.Name] = tl.ReadOnlyHint
	}
	if byTool["get_records"] {
		t.Errorf("get_records ReadOnlyHint = true, want false when destructiveHint is true and readOnlyHint is omitted")
	}
	if !byTool["get_safe"] {
		t.Errorf("get_safe ReadOnlyHint = false, want true when destructiveHint is false and readOnlyHint is omitted")
	}
}
