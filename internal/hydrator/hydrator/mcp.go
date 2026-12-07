package hydrator

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	defaultMCPDiscoverTimeout = 30 * time.Second
	mcpListGraceTimeout       = 5 * time.Second
	maxMCPConfigBytes         = 2 << 20
	maxMCPListOutputBytes     = 2 << 20
	maxMCPListStderrBytes     = 8 << 10
	maxMCPToolSchemaBytes     = 512 << 10
	maxMCPTotalSchemaFiles    = 4096
	maxMCPTotalSchemaBytes    = 32 << 20
	maxMCPCatalogBytes        = 4 << 20
	maxMCPDescriptionRunes    = 160
)

var (
	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	multiSpaceRE = regexp.MustCompile(`\s{2,}`)
	urlTokenRE   = regexp.MustCompile(`(?i)https?://[^\s<>"'` + "`" + `]+`)
)

// MCPCatalogPath returns the canonical 0600 cache path for discovered MCP tools under ownDir.
func MCPCatalogPath(ownDir string) string {
	return filepath.Join(ownDir, "hydrator-mcp.json")
}

// MCPDiscoverer discovers active standalone and plugin-bundled MCP servers and
// intersects them with cached local Antigravity tool schemas without storing
// commands, URLs, headers, env values, or credentials.
type MCPDiscoverer struct {
	Bin            string
	HomeDir        string
	Timeout        time.Duration
	Now            func() time.Time
	maxListBytes   int
	maxSchemaFiles int
	maxSchemaBytes int64
}

type mcpSchemaBudget struct {
	maxFiles  int
	maxBytes  int64
	readFiles int
	readBytes int64
}

// Sync serializes discovery through atomic catalog publication under lock so
// overlapping refreshes never let an older discovery overwrite a newer catalog.
func (d MCPDiscoverer) Sync(ctx context.Context, cachePath string) (ctxbundle.MCPCatalog, error) {
	if err := ctx.Err(); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	cachePath = strings.TrimSpace(cachePath)
	if cachePath != "" {
		release, err := lock.AcquireWait(ctx, filepath.Dir(cachePath), "hydrator-mcp")
		if err != nil {
			return ctxbundle.MCPCatalog{}, err
		}
		defer release()
	}
	cat, err := d.Discover(ctx)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	if err := ctx.Err(); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	if cachePath != "" {
		if err := SaveMCPCatalog(cachePath, cat); err != nil {
			return ctxbundle.MCPCatalog{}, err
		}
	}
	return cat, nil
}

type discoveredServer struct {
	meta     ctxbundle.MCPServer
	disabled bool
	filter   mcpToolFilter
	collided bool
}

// Discover inspects active standalone and plugin-bundled MCP configurations and
// intersects them with cached tool schemas under ~/.gemini/antigravity-cli/mcp/
// and ~/.gemini/antigravity/mcp/.
func (d MCPDiscoverer) Discover(ctx context.Context) (ctxbundle.MCPCatalog, error) {
	if err := ctx.Err(); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	home := strings.TrimSpace(d.HomeDir)
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return ctxbundle.MCPCatalog{}, fmt.Errorf("resolve home directory: %w", err)
		}
	}
	bin := cmp.Or(strings.TrimSpace(d.Bin), "agy")
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = defaultMCPDiscoverTimeout
	}
	now := time.Now().UTC()
	if d.Now != nil {
		now = d.Now().UTC()
	}

	var warnings []string
	servers := map[string]*discoveredServer{}

	// 1. Standalone config (~/.gemini/config/mcp_config.json): structured source of truth for names/transports/filters.
	standaloneCfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	standaloneEntries, standaloneErr := readMCPConfigFile(standaloneCfgPath)
	if standaloneErr != nil {
		warnings = append(warnings, redactText("standalone mcp_config.json: "+standaloneErr.Error()))
	}
	for name, entry := range standaloneEntries {
		if len(secretscan.Found(name)) > 0 {
			warnings = append(warnings, "withheld credential-shaped standalone MCP server name")
			continue
		}
		servers[name] = &discoveredServer{
			meta: ctxbundle.MCPServer{
				Name:      name,
				Source:    ctxbundle.MCPSourceStandalone,
				Transport: entry.transport,
				Status:    entry.initialStatus(ctxbundle.MCPStatusUnknown),
			},
			disabled: entry.disabled,
			filter:   entry.filter,
		}
	}

	// 2. Enabled plugins via `agy plugin list` + ~/.gemini/config/plugins/<plugin>/mcp_config.json.
	enabledPlugins, disabledPlugins, err := d.listPlugins(ctx, bin, home, timeout)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	blockedPlugins := make(map[string]bool, len(disabledPlugins))
	for _, p := range disabledPlugins {
		blockedPlugins[p] = true
	}
	pluginsRoot := filepath.Join(home, ".gemini", "config", "plugins")
	for _, pluginName := range enabledPlugins {
		if err := ctx.Err(); err != nil {
			return ctxbundle.MCPCatalog{}, err
		}
		cfgPath := filepath.Join(pluginsRoot, pluginName, "mcp_config.json")
		entries, err := readMCPConfigFile(cfgPath)
		if err != nil {
			blockedPlugins[pluginName] = true
			warnings = append(warnings, redactText(fmt.Sprintf("plugin %s mcp_config.json: %v", pluginName, err)))
			continue
		}
		for shortName, entry := range entries {
			fullName := pluginName + "_" + shortName
			if !ctxbundle.ValidMCPServer(fullName) || len(secretscan.Found(fullName)) > 0 {
				warnings = append(warnings, "ignored invalid plugin MCP server")
				continue
			}
			if prev, exists := servers[fullName]; exists {
				prev.collided = true
				warnings = append(warnings, fmt.Sprintf("omitted colliding MCP server %q (%s vs plugin %s)", fullName, prev.meta.Source, pluginName))
				continue
			}
			servers[fullName] = &discoveredServer{
				meta: ctxbundle.MCPServer{
					Name:      fullName,
					Source:    ctxbundle.MCPSourcePlugin,
					Plugin:    pluginName,
					Transport: entry.transport,
					Status:    entry.initialStatus(ctxbundle.MCPStatusEnabled),
				},
				disabled: entry.disabled,
				filter:   entry.filter,
			}
		}
	}

	// 3. Enrich live availability (`enabled` / `connected` / `disabled`) from `agy mcp list` (columns NAME/TYPE/STATUS only).
	cliRows, err := d.runMCPList(ctx, bin, home, timeout)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	for name, row := range cliRows {
		if cur, exists := servers[name]; exists {
			if cur.collided {
				continue
			}
			if cur.meta.Source == ctxbundle.MCPSourcePlugin && blockedPlugins[cur.meta.Plugin] {
				continue
			}
			if row.transport != "" {
				cur.meta.Transport = row.transport
			}
			if !cur.disabled {
				cur.meta.Status = row.status
			}
			continue
		}
		if matchesPluginPrefix(name, blockedPlugins) {
			continue
		}
		// Allow CLI-only standalone discovery when standalone mcp_config.json wasn't present/listed,
		// provided standalone config didn't fail to parse and the name isn't a disabled plugin prefix.
		if standaloneErr != nil {
			continue
		}
		if _, hasStandalone := standaloneEntries[name]; !hasStandalone {
			if len(secretscan.Found(name)) > 0 {
				warnings = append(warnings, "withheld credential-shaped MCP server name")
				continue
			}
			srv := ctxbundle.MCPServer{
				Name:      name,
				Source:    ctxbundle.MCPSourceStandalone,
				Transport: row.transport,
				Status:    row.status,
			}
			if pluginName := matchEnabledPluginPrefix(name, enabledPlugins); pluginName != "" {
				srv.Source = ctxbundle.MCPSourcePlugin
				srv.Plugin = pluginName
			}
			servers[name] = &discoveredServer{
				meta:     srv,
				disabled: row.status == ctxbundle.MCPStatusDisabled,
			}
		}
	}

	// 4. Bounded schema intersection across Antigravity CLI and IDE/App schema caches.
	schemaRoots := []string{
		filepath.Join(home, ".gemini", "antigravity-cli", "mcp"),
		filepath.Join(home, ".gemini", "antigravity", "mcp"),
	}
	budget := &mcpSchemaBudget{
		maxFiles: d.maxSchemaFiles,
		maxBytes: d.maxSchemaBytes,
	}
	if budget.maxFiles <= 0 {
		budget.maxFiles = maxMCPTotalSchemaFiles
	}
	if budget.maxBytes <= 0 {
		budget.maxBytes = maxMCPTotalSchemaBytes
	}

	knownNames := make(map[string]bool, len(servers))
	for name, srv := range servers {
		if !srv.collided {
			knownNames[name] = true
		}
	}
	staleCount, err := countStaleSchemaDirs(ctx, schemaRoots, knownNames, budget)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}

	var outServers []ctxbundle.MCPServer
	for _, name := range sortedMapKeys(servers) {
		if err := ctx.Err(); err != nil {
			return ctxbundle.MCPCatalog{}, err
		}
		srv := servers[name]
		if srv.collided || srv.disabled {
			continue
		}
		meta := srv.meta
		if meta.Status != ctxbundle.MCPStatusEnabled && meta.Status != ctxbundle.MCPStatusConnected {
			meta.Cached = false
			outServers = append(outServers, meta)
			continue
		}
		tools, err := loadServerTools(ctx, schemaRoots, name, srv.filter, budget)
		if err != nil {
			return ctxbundle.MCPCatalog{}, err
		}
		if len(tools) > 0 {
			meta.Cached = true
			meta.Tools = tools
		} else {
			meta.Cached = false
		}
		outServers = append(outServers, meta)
	}

	return ctxbundle.MCPCatalog{
		Version:        1,
		SyncedAt:       now,
		Servers:        outServers,
		StaleCacheDirs: staleCount,
		Warnings:       warnings,
	}, nil
}

func (d MCPDiscoverer) runListCommand(ctx context.Context, bin, home string, timeout time.Duration, args ...string) ([]byte, error) {
	if _, err := exec.LookPath(bin); err != nil {
		return nil, err
	}
	workDir, err := os.MkdirTemp("", "agy-mcp-discover-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, bin, args...)
	cmd.Dir = workDir
	cmd.Env = proc.CleanEnv("HOME=" + home)
	proc.Group(cmd, mcpListGraceTimeout)

	maxBytes := d.maxListBytes
	if maxBytes <= 0 {
		maxBytes = maxMCPListOutputBytes
	}
	stdout := &limitedBuffer{max: maxBytes}
	stderr := &limitedBuffer{max: maxMCPListStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s %s: %w", filepath.Base(bin), strings.Join(args, " "), err)
	}
	if stdout.truncated {
		return nil, fmt.Errorf("%s %s exceeded %d-byte output limit", filepath.Base(bin), strings.Join(args, " "), maxBytes)
	}
	return stdout.buf.Bytes(), nil
}

type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.max > 0 && b.buf.Len()+len(p) > b.max {
		b.truncated = true
		rem := b.max - b.buf.Len()
		if rem > 0 {
			b.buf.Write(p[:rem])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

type cliMCPRow struct {
	transport string
	status    string
}

// runMCPList runs `agy mcp list` and reads only NAME, TYPE, and STATUS columns
// from recognized table headers, discarding COMMAND/URL/env columns completely.
func (d MCPDiscoverer) runMCPList(ctx context.Context, bin, home string, timeout time.Duration) (map[string]cliMCPRow, error) {
	out, err := d.runListCommand(ctx, bin, home, timeout, "mcp", "list")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New(redactText("agy mcp list unavailable: " + err.Error()))
	}
	rows, ok := parseMCPListTable(string(out))
	if !ok {
		return nil, errors.New("agy mcp list output had no recognized header")
	}
	return rows, nil
}

func parseMCPListTable(raw string) (map[string]cliMCPRow, bool) {
	cleaned := ansiEscapeRE.ReplaceAllString(raw, "")
	out := map[string]cliMCPRow{}
	nameIdx, typeIdx, statusIdx := -1, -1, -1
	delim := delimSpaces
	foundHeader := false
	emptyConfirmed := false

	for _, line := range strings.Split(cleaned, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || isBorderLine(trimmed) {
			continue
		}
		if strings.EqualFold(trimmed, "No MCP servers configured.") || strings.EqualFold(trimmed, "No MCP servers configured") {
			emptyConfirmed = true
			continue
		}
		if !foundHeader {
			delim = headerDelimiter(line)
			fields := splitTableRow(line, delim)
			for i, f := range fields {
				switch strings.ToUpper(f) {
				case "NAME":
					nameIdx = i
				case "TYPE", "TRANSPORT":
					typeIdx = i
				case "STATUS", "STATE":
					statusIdx = i
				}
			}
			if nameIdx >= 0 && statusIdx >= 0 {
				foundHeader = true
			} else {
				nameIdx, typeIdx, statusIdx = -1, -1, -1
			}
			continue
		}
		fields := splitTableRow(line, delim)
		if nameIdx >= len(fields) {
			continue
		}
		name := fields[nameIdx]
		if !ctxbundle.ValidMCPServer(name) {
			continue
		}
		var rawType, rawStatus string
		if typeIdx >= 0 && typeIdx < len(fields) {
			rawType = fields[typeIdx]
		}
		if statusIdx >= 0 && statusIdx < len(fields) {
			rawStatus = fields[statusIdx]
		}
		out[name] = cliMCPRow{
			transport: normalizeTransport(rawType),
			status:    normalizeStatus(rawStatus),
		}
	}
	return out, foundHeader || emptyConfirmed
}

func (d MCPDiscoverer) listPlugins(ctx context.Context, bin, home string, timeout time.Duration) (enabled, disabled []string, err error) {
	out, err := d.runListCommand(ctx, bin, home, timeout, "plugin", "list")
	if err != nil {
		return nil, nil, fmt.Errorf("agy plugin list: %s", redactText(err.Error()))
	}
	enabled, disabled, ok := parsePluginListOutput(string(out))
	if !ok {
		return nil, nil, errors.New("agy plugin list returned unrecognized output")
	}
	return enabled, disabled, nil
}

func parsePluginListOutput(raw string) (enabled, disabled []string, ok bool) {
	cleaned := strings.TrimSpace(ansiEscapeRE.ReplaceAllString(raw, ""))
	if cleaned == "" {
		return nil, nil, false
	}
	if strings.HasPrefix(cleaned, "[") || strings.HasPrefix(cleaned, "{") {
		if en, dis, jsonOK := parsePluginListJSON([]byte(cleaned)); jsonOK {
			return en, dis, true
		}
	}
	enSet := map[string]bool{}
	disSet := map[string]bool{}
	add := func(name string, isEnabled bool) {
		if !ctxbundle.ValidMCPServer(name) {
			return
		}
		if isEnabled {
			enSet[name] = true
		} else {
			disSet[name] = true
		}
	}

	nameIdx, statusIdx := -1, -1
	delim := delimSpaces
	foundHeader := false
	sawInstalledHeader := false

	for _, line := range strings.Split(cleaned, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || isBorderLine(trimmed) {
			continue
		}
		if strings.EqualFold(trimmed, "Installed plugins:") || strings.EqualFold(trimmed, "No plugins installed.") || strings.EqualFold(trimmed, "No plugins installed") {
			sawInstalledHeader = true
			continue
		}
		if strings.HasPrefix(trimmed, "- ") {
			item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
			name, meta, hasParen := strings.Cut(item, "(")
			name = strings.TrimSpace(name)
			if ctxbundle.ValidMCPServer(name) {
				sawInstalledHeader = true
				isDis := hasParen && strings.Contains(strings.ToLower(meta), "disabled")
				add(name, !isDis)
			}
			continue
		}
		if !foundHeader {
			delim = headerDelimiter(line)
			fields := splitTableRow(line, delim)
			for i, f := range fields {
				switch strings.ToUpper(f) {
				case "NAME", "PLUGIN":
					nameIdx = i
				case "STATUS", "STATE":
					statusIdx = i
				}
			}
			if nameIdx >= 0 && statusIdx >= 0 {
				foundHeader = true
			} else {
				nameIdx, statusIdx = -1, -1
			}
			continue
		}
		fields := splitTableRow(line, delim)
		if nameIdx >= len(fields) || statusIdx >= len(fields) {
			continue
		}
		add(fields[nameIdx], !strings.Contains(strings.ToLower(fields[statusIdx]), "disabled"))
	}
	if !foundHeader && !sawInstalledHeader {
		return nil, nil, false
	}
	return sortedBoolKeys(enSet), sortedBoolKeys(disSet), true
}

func parsePluginListJSON(raw []byte) (enabled, disabled []string, ok bool) {
	type entry struct {
		Name    string `json:"name"`
		Enabled *bool  `json:"enabled"`
		Status  string `json:"status"`
	}
	var items []entry
	if err := json.Unmarshal(raw, &items); err != nil {
		var wrap struct {
			Plugins []entry `json:"plugins"`
		}
		if err2 := json.Unmarshal(raw, &wrap); err2 != nil || wrap.Plugins == nil {
			return nil, nil, false
		}
		items = wrap.Plugins
	}
	enSet := map[string]bool{}
	disSet := map[string]bool{}
	for _, it := range items {
		name := strings.TrimSpace(it.Name)
		if !ctxbundle.ValidMCPServer(name) {
			continue
		}
		isEnabled := !strings.Contains(strings.ToLower(it.Status), "disabled")
		if it.Enabled != nil {
			isEnabled = *it.Enabled
		}
		if isEnabled {
			enSet[name] = true
		} else {
			disSet[name] = true
		}
	}
	return sortedBoolKeys(enSet), sortedBoolKeys(disSet), true
}

type mcpConfigEntry struct {
	transport string
	disabled  bool
	filter    mcpToolFilter
}

func (e mcpConfigEntry) initialStatus(defaultStatus string) string {
	if e.disabled {
		return ctxbundle.MCPStatusDisabled
	}
	return defaultStatus
}

type mcpToolFilter struct {
	hasAllowed bool
	allowed    map[string]bool
	disabled   map[string]bool
}

func (f mcpToolFilter) permits(toolName string) bool {
	if f.disabled[toolName] {
		return false
	}
	if f.hasAllowed && !f.allowed[toolName] {
		return false
	}
	return true
}

type rawMCPConfig struct {
	MCPServers map[string]rawMCPServer `json:"mcpServers"`
}

type rawMCPServer struct {
	Command       string    `json:"command"`
	ServerURL     string    `json:"serverUrl"`
	URL           string    `json:"url"`
	Disabled      bool      `json:"disabled"`
	Enabled       *bool     `json:"enabled"`
	DisabledTools []string  `json:"disabledTools"`
	EnabledTools  *[]string `json:"enabledTools"`
}

func readMCPConfigFile(path string) (map[string]mcpConfigEntry, error) {
	raw, exists, err := readRegularLimited(path, maxMCPConfigBytes)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	var parsed rawMCPConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	out := make(map[string]mcpConfigEntry, len(parsed.MCPServers))
	for name, srv := range parsed.MCPServers {
		name = strings.TrimSpace(name)
		if !ctxbundle.ValidMCPServer(name) {
			continue
		}
		transport := ""
		if strings.TrimSpace(srv.ServerURL) != "" || strings.TrimSpace(srv.URL) != "" {
			transport = "http"
		} else if strings.TrimSpace(srv.Command) != "" {
			transport = "stdio"
		}
		disabled := srv.Disabled || (srv.Enabled != nil && !*srv.Enabled)
		filter := mcpToolFilter{}
		if len(srv.DisabledTools) > 0 {
			filter.disabled = make(map[string]bool, len(srv.DisabledTools))
			for _, t := range srv.DisabledTools {
				filter.disabled[strings.TrimSpace(t)] = true
			}
		}
		if srv.EnabledTools != nil {
			filter.hasAllowed = true
			filter.allowed = make(map[string]bool, len(*srv.EnabledTools))
			for _, t := range *srv.EnabledTools {
				filter.allowed[strings.TrimSpace(t)] = true
			}
		}
		out[name] = mcpConfigEntry{
			transport: transport,
			disabled:  disabled,
			filter:    filter,
		}
	}
	return out, nil
}

func countStaleSchemaDirs(ctx context.Context, roots []string, known map[string]bool, budget *mcpSchemaBudget) (int, error) {
	seenStale := map[string]bool{}
	for _, rootPath := range roots {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		root, err := os.OpenRoot(rootPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return 0, err
		}
		f, err := root.Open(".")
		if err != nil {
			_ = root.Close()
			return 0, err
		}
		for {
			if err := ctx.Err(); err != nil {
				_ = f.Close()
				_ = root.Close()
				return 0, err
			}
			entries, rerr := f.ReadDir(256)
			for _, ent := range entries {
				budget.readFiles++
				if budget.readFiles > budget.maxFiles {
					_ = f.Close()
					_ = root.Close()
					return 0, fmt.Errorf("mcp schema scan exceeded %d entries", budget.maxFiles)
				}
				if !ent.IsDir() {
					continue
				}
				name := ent.Name()
				if !known[name] {
					seenStale[name] = true
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				_ = f.Close()
				_ = root.Close()
				return 0, rerr
			}
		}
		_ = f.Close()
		_ = root.Close()
	}
	return len(seenStale), nil
}

func loadServerTools(ctx context.Context, roots []string, serverName string, filter mcpToolFilter, budget *mcpSchemaBudget) ([]ctxbundle.MCPTool, error) {
	byName := map[string]ctxbundle.MCPTool{}
	for _, rootPath := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cacheRoot, err := os.OpenRoot(rootPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
				continue
			}
			return nil, err
		}
		root, err := cacheRoot.OpenRoot(serverName)
		_ = cacheRoot.Close()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
				continue
			}
			return nil, err
		}
		f, err := root.Open(".")
		if err != nil {
			_ = root.Close()
			return nil, err
		}
		for {
			if err := ctx.Err(); err != nil {
				_ = f.Close()
				_ = root.Close()
				return nil, err
			}
			entries, rerr := f.ReadDir(256)
			for _, ent := range entries {
				budget.readFiles++
				if budget.readFiles > budget.maxFiles {
					_ = f.Close()
					_ = root.Close()
					return nil, fmt.Errorf("mcp schema scan exceeded %d entries", budget.maxFiles)
				}
				if ent.IsDir() || filepath.Ext(ent.Name()) != ".json" {
					continue
				}
				tl, ok, err := readOneToolSchema(root, ent.Name(), filter, budget)
				if err != nil {
					_ = f.Close()
					_ = root.Close()
					return nil, err
				}
				if ok {
					if _, exists := byName[tl.Name]; !exists {
						byName[tl.Name] = tl
					}
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				_ = f.Close()
				_ = root.Close()
				return nil, rerr
			}
		}
		_ = f.Close()
		_ = root.Close()
	}
	if len(byName) == 0 {
		return nil, nil
	}
	tools := make([]ctxbundle.MCPTool, 0, len(byName))
	for _, tl := range byName {
		tools = append(tools, tl)
	}
	slices.SortFunc(tools, func(a, b ctxbundle.MCPTool) int { return strings.Compare(a.Name, b.Name) })
	return tools, nil
}

func readOneToolSchema(root *os.Root, filename string, filter mcpToolFilter, budget *mcpSchemaBudget) (ctxbundle.MCPTool, bool, error) {
	info, err := root.Lstat(filename)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ctxbundle.MCPTool{}, false, nil
		}
		return ctxbundle.MCPTool{}, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxMCPToolSchemaBytes {
		return ctxbundle.MCPTool{}, false, nil
	}
	remaining := budget.maxBytes - budget.readBytes
	if remaining <= 0 || info.Size() > remaining {
		return ctxbundle.MCPTool{}, false, fmt.Errorf("mcp schema scan exceeded %d bytes", budget.maxBytes)
	}
	readLimit := min(int64(maxMCPToolSchemaBytes), remaining)
	f, err := openVerifiedRegular(root, filename, info)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ctxbundle.MCPTool{}, false, nil
		}
		return ctxbundle.MCPTool{}, false, err
	}
	raw, rerr := io.ReadAll(io.LimitReader(f, readLimit+1))
	_ = f.Close()
	budget.readBytes += int64(len(raw))
	if budget.readBytes > budget.maxBytes {
		return ctxbundle.MCPTool{}, false, fmt.Errorf("mcp schema scan exceeded %d bytes", budget.maxBytes)
	}
	if rerr != nil {
		return ctxbundle.MCPTool{}, false, rerr
	}
	if int64(len(raw)) > maxMCPToolSchemaBytes {
		return ctxbundle.MCPTool{}, false, nil
	}

	var schema struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Annotations *struct {
			ReadOnlyHint    *bool `json:"readOnlyHint"`
			DestructiveHint *bool `json:"destructiveHint"`
		} `json:"annotations"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return ctxbundle.MCPTool{}, false, nil
	}
	toolName := strings.TrimSpace(schema.Name)
	if toolName == "" {
		toolName = strings.TrimSuffix(filename, ".json")
	}
	if !ctxbundle.ValidMCPTool(toolName) || len(secretscan.Found(toolName)) > 0 || !filter.permits(toolName) {
		return ctxbundle.MCPTool{}, false, nil
	}
	desc, fullDesc, withheld := sanitizeMCPDescription(schema.Description)
	readOnly := false
	if !withheld {
		if schema.Annotations != nil && schema.Annotations.ReadOnlyHint != nil {
			readOnly = *schema.Annotations.ReadOnlyHint && (schema.Annotations.DestructiveHint == nil || !*schema.Annotations.DestructiveHint)
		} else {
			readOnly = ClassifyReadOnlyHint(toolName, fullDesc)
		}
	}
	return ctxbundle.MCPTool{
		Name:         toolName,
		Description:  desc,
		ReadOnlyHint: readOnly,
	}, true, nil
}

func sanitizeMCPDescription(raw string) (clipped, full string, withheld bool) {
	if rules := credentialURLRules(raw); len(rules) > 0 {
		w := withheldRules(rules)
		return w, w, true
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		w := withheldRules(rules)
		return w, w, true
	}
	cleaned = urlTokenRE.ReplaceAllStringFunc(cleaned, ctxbundle.StripURLQuery)
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		w := withheldRules(rules)
		return w, w, true
	}
	return clipRunes(cleaned, maxMCPDescriptionRunes), cleaned, false
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	i := 0
	for n := range maxRunes - 1 {
		_ = n
		_, w := utf8.DecodeRuneInString(s[i:])
		if w == 0 {
			break
		}
		i += w
	}
	return s[:i] + "…"
}

var readOnlyNamePrefixes = []string{
	"get_", "list_", "search_", "lookup_", "read_", "describe_", "answer_",
	"query_", "fetch_", "find_", "inspect_", "show_", "view_",
}

var mutatingNameTokens = map[string]bool{
	"write": true, "create": true, "update": true, "delete": true, "remove": true, "drop": true, "edit": true,
	"post": true, "put": true, "patch": true, "publish": true, "execute": true, "run": true, "cancel": true,
	"archive": true, "start": true, "submit": true, "reply": true, "approve": true, "reopen": true, "resolve": true,
	"rename": true, "reindex": true, "connect": true, "disconnect": true, "assign": true, "set": true,
	"mutate": true, "modify": true,
}

var mutatingDescRE = regexp.MustCompile(`\b(` +
	`writ(e|es|ing)|creat(e|es|ing)|updat(e|es|ing)|delet(e|es|ing)|` +
	`remov(e|es|ing)|drop(s|ping)?|edit(s|ing)?|post(s|ing)?|put(s|ting)?|` +
	`patch(es|ing)?|publish(es|ing)?|execut(e|es|ing)|run(s|ning)?|cancel(s|ing|ling)?|` +
	`archiv(e|es|ing)|start(s|ing)?|submit(s|ting)?|repl(y|ies|ying)|` +
	`approv(e|es|ing)|reopen(s|ing)?|resolv(e|es|ing)|renam(e|es|ing)|` +
	`reindex(es|ing)?|(?:dis)?connect(s|ing)?|assign(s|ing)?|sets?|` +
	`mutat(e|es|ing)|modif(y|ies|ying)` +
	`)\b`)

// ClassifyReadOnlyHint conservatively classifies an MCP tool as read-looking
// from its name and description; ambiguous or mutating tools return false.
func ClassifyReadOnlyHint(toolName, description string) bool {
	lowerName := strings.ToLower(strings.TrimSpace(toolName))
	if lowerName == "" {
		return false
	}
	matched := false
	for _, p := range readOnlyNamePrefixes {
		if strings.HasPrefix(lowerName, p) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, tok := range strings.FieldsFunc(lowerName, func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	}) {
		if mutatingNameTokens[tok] {
			return false
		}
	}
	lowerDesc := strings.ToLower(description)
	return !mutatingDescRE.MatchString(lowerDesc)
}

// SaveMCPCatalog writes cat atomically to path with mode 0600.
func SaveMCPCatalog(path string, cat ctxbundle.MCPCatalog) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("mcp catalog path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), layout.DirMode); err != nil {
		return err
	}
	if cat.Version == 0 {
		cat.Version = 1
	}
	payload, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	if int64(len(payload)) > maxMCPCatalogBytes {
		return fmt.Errorf("mcp catalog exceeds %d bytes", maxMCPCatalogBytes)
	}
	return writeAtomicFile(path, payload, layout.FileMode)
}

// LoadMCPCatalog reads a cached MCP catalog from path, returning false when absent.
func LoadMCPCatalog(path string) (ctxbundle.MCPCatalog, bool, error) {
	if strings.TrimSpace(path) == "" {
		return ctxbundle.MCPCatalog{}, false, errors.New("mcp catalog path is empty")
	}
	raw, exists, err := readRegularLimited(path, maxMCPCatalogBytes)
	if err != nil || !exists {
		return ctxbundle.MCPCatalog{}, false, err
	}
	var cat ctxbundle.MCPCatalog
	if err := json.Unmarshal(raw, &cat); err != nil {
		return ctxbundle.MCPCatalog{}, false, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	if cat.Version == 0 {
		cat.Version = 1
	}
	return cat, true, nil
}

func readRegularLimited(path string, maxBytes int64) ([]byte, bool, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer root.Close()
	info, err := root.Lstat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%s is not a regular file", base)
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, false, fmt.Errorf("%s exceeds %d bytes", base, maxBytes)
	}
	f, err := openVerifiedRegular(root, base, info)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, false, err
	}
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		return nil, false, fmt.Errorf("%s exceeds %d bytes", base, maxBytes)
	}
	return raw, true, nil
}

type tableDelimiter int

const (
	delimSpaces tableDelimiter = iota
	delimTab
	delimPipe
)

func headerDelimiter(line string) tableDelimiter {
	if strings.Contains(line, "\t") {
		return delimTab
	}
	if strings.Contains(line, "|") {
		return delimPipe
	}
	return delimSpaces
}

func splitTableRow(line string, delim tableDelimiter) []string {
	var raw []string
	switch delim {
	case delimTab:
		raw = strings.Split(line, "\t")
	case delimPipe:
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimPrefix(trimmed, "|")
		trimmed = strings.TrimSuffix(trimmed, "|")
		raw = strings.Split(trimmed, "|")
	default:
		raw = multiSpaceRE.Split(strings.TrimSpace(line), -1)
	}
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		out = append(out, strings.TrimSpace(part))
	}
	return out
}

func isBorderLine(trimmed string) bool {
	return strings.Trim(trimmed, "-+=|_ \t") == ""
}

func normalizeTransport(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "stdio", "http", "sse":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func normalizeStatus(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case s == ctxbundle.MCPStatusEnabled || s == "ready" || s == "ok":
		return ctxbundle.MCPStatusEnabled
	case s == ctxbundle.MCPStatusConnected:
		return ctxbundle.MCPStatusConnected
	case strings.Contains(s, "disable"):
		return ctxbundle.MCPStatusDisabled
	case strings.Contains(s, "disconnect") || strings.Contains(s, "unauth") || strings.Contains(s, "sign"):
		return ctxbundle.MCPStatusDisconnected
	default:
		return ctxbundle.MCPStatusUnknown
	}
}

func matchesPluginPrefix(serverName string, set map[string]bool) bool {
	for p := range set {
		if strings.HasPrefix(serverName, p+"_") {
			return true
		}
	}
	return false
}

func matchEnabledPluginPrefix(serverName string, enabled []string) string {
	best := ""
	for _, p := range enabled {
		if strings.HasPrefix(serverName, p+"_") && len(p) > len(best) {
			best = p
		}
	}
	return best
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func sortedBoolKeys(m map[string]bool) []string {
	return sortedMapKeys(m)
}
