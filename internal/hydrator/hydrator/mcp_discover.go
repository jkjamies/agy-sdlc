package hydrator

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	defaultMCPDiscoverTimeout = 30 * time.Second
	mcpListGraceTimeout       = 5 * time.Second
	maxMCPListOutputBytes     = 2 << 20
	maxMCPListStderrBytes     = 8 << 10
)

var (
	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	multiSpaceRE = regexp.MustCompile(`\s{2,}`)
)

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

type mcpDiscoveryState struct {
	servers           map[string]*discoveredServer
	standaloneEntries map[string]mcpConfigEntry
	standaloneErr     error
	enabledPlugins    []string
	blockedPlugins    map[string]bool
	warnings          []string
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

	st := &mcpDiscoveryState{servers: map[string]*discoveredServer{}}
	st.loadStandalone(home)

	enabledPlugins, disabledPlugins, err := d.listPlugins(ctx, bin, home, timeout)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	if err := st.loadPlugins(ctx, home, enabledPlugins, disabledPlugins); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}

	cliRows, err := d.runMCPList(ctx, bin, home, timeout)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	st.mergeCLIRows(cliRows)

	outServers, staleCount, err := d.intersectServerSchemas(ctx, home, st.servers)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	return ctxbundle.MCPCatalog{
		Version:        1,
		SyncedAt:       now,
		Servers:        outServers,
		StaleCacheDirs: staleCount,
		Warnings:       st.warnings,
	}, nil
}

func (s *mcpDiscoveryState) loadStandalone(home string) {
	cfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	entries, err := readMCPConfigFile(cfgPath)
	s.standaloneEntries = entries
	s.standaloneErr = err
	if err != nil {
		s.warnings = append(s.warnings, redactText("standalone mcp_config.json: "+err.Error()))
	}
	for name, entry := range entries {
		if len(secretscan.Found(name)) > 0 {
			s.warnings = append(s.warnings, "withheld credential-shaped standalone MCP server name")
			continue
		}
		s.servers[name] = &discoveredServer{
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
}

func (s *mcpDiscoveryState) loadPlugins(ctx context.Context, home string, enabledPlugins, disabledPlugins []string) error {
	s.enabledPlugins = enabledPlugins
	s.blockedPlugins = make(map[string]bool, len(disabledPlugins))
	for _, p := range disabledPlugins {
		s.blockedPlugins[p] = true
	}
	pluginsRoot := filepath.Join(home, ".gemini", "config", "plugins")
	for _, pluginName := range enabledPlugins {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.blockedPlugins[pluginName] {
			continue
		}
		cfgPath := filepath.Join(pluginsRoot, pluginName, "mcp_config.json")
		entries, err := readMCPConfigFile(cfgPath)
		if err != nil {
			s.blockedPlugins[pluginName] = true
			s.warnings = append(s.warnings, redactText(fmt.Sprintf("plugin %s mcp_config.json: %v", pluginName, err)))
			continue
		}
		s.registerPluginEntries(pluginName, entries)
	}
	return nil
}

func (s *mcpDiscoveryState) registerPluginEntries(pluginName string, entries map[string]mcpConfigEntry) {
	for shortName, entry := range entries {
		fullName := pluginName + "_" + shortName
		if !ctxbundle.ValidMCPServer(fullName) || len(secretscan.Found(fullName)) > 0 {
			s.warnings = append(s.warnings, "ignored invalid plugin MCP server")
			continue
		}
		if prev, exists := s.servers[fullName]; exists {
			prev.collided = true
			s.warnings = append(s.warnings, fmt.Sprintf("omitted colliding MCP server %q (%s vs plugin %s)", fullName, prev.meta.Source, pluginName))
			continue
		}
		s.servers[fullName] = &discoveredServer{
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

func (s *mcpDiscoveryState) mergeCLIRows(cliRows map[string]cliMCPRow) {
	for name, row := range cliRows {
		if cur, exists := s.servers[name]; exists {
			if cur.collided {
				continue
			}
			if cur.meta.Source == ctxbundle.MCPSourcePlugin && s.blockedPlugins[cur.meta.Plugin] {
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
		if matchesPluginPrefix(name, s.blockedPlugins) || s.standaloneErr != nil {
			continue
		}
		// Allow CLI-only standalone discovery when standalone mcp_config.json wasn't present/listed,
		// provided standalone config didn't fail to parse and the name isn't a disabled plugin prefix.
		if _, hasStandalone := s.standaloneEntries[name]; hasStandalone {
			continue
		}
		if len(secretscan.Found(name)) > 0 {
			s.warnings = append(s.warnings, "withheld credential-shaped MCP server name")
			continue
		}
		srv := ctxbundle.MCPServer{
			Name:      name,
			Source:    ctxbundle.MCPSourceStandalone,
			Transport: row.transport,
			Status:    row.status,
		}
		if pluginName := matchEnabledPluginPrefix(name, s.enabledPlugins); pluginName != "" {
			srv.Source = ctxbundle.MCPSourcePlugin
			srv.Plugin = pluginName
		}
		s.servers[name] = &discoveredServer{
			meta:     srv,
			disabled: row.status == ctxbundle.MCPStatusDisabled,
		}
	}
}

func (d MCPDiscoverer) intersectServerSchemas(ctx context.Context, home string, servers map[string]*discoveredServer) ([]ctxbundle.MCPServer, int, error) {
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
		return nil, 0, err
	}

	var outServers []ctxbundle.MCPServer
	for _, name := range sortedMapKeys(servers) {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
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
			return nil, 0, err
		}
		if len(tools) > 0 {
			meta.Cached = true
			meta.Tools = tools
		} else {
			meta.Cached = false
		}
		outServers = append(outServers, meta)
	}
	return outServers, staleCount, nil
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
			delim, nameIdx, typeIdx, statusIdx, foundHeader = parseMCPTableHeader(line)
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

func parseMCPTableHeader(line string) (tableDelimiter, int, int, int, bool) {
	delim := headerDelimiter(line)
	fields := splitTableRow(line, delim)
	nameIdx, typeIdx, statusIdx := -1, -1, -1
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
		return delim, nameIdx, typeIdx, statusIdx, true
	}
	return delimSpaces, -1, -1, -1, false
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
			if name, isEnabled, valid := parsePluginBullet(trimmed); valid {
				sawInstalledHeader = true
				add(name, isEnabled)
			}
			continue
		}
		if !foundHeader {
			delim, nameIdx, statusIdx, foundHeader = parsePluginTableHeader(line)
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

func parsePluginBullet(trimmed string) (string, bool, bool) {
	item := strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
	name, meta, hasParen := strings.Cut(item, "(")
	name = strings.TrimSpace(name)
	if !ctxbundle.ValidMCPServer(name) {
		return "", false, false
	}
	isDisabled := hasParen && strings.Contains(strings.ToLower(meta), "disabled")
	return name, !isDisabled, true
}

func parsePluginTableHeader(line string) (tableDelimiter, int, int, bool) {
	delim := headerDelimiter(line)
	fields := splitTableRow(line, delim)
	nameIdx, statusIdx := -1, -1
	for i, f := range fields {
		switch strings.ToUpper(f) {
		case "NAME", "PLUGIN":
			nameIdx = i
		case "STATUS", "STATE":
			statusIdx = i
		}
	}
	if nameIdx >= 0 && statusIdx >= 0 {
		return delim, nameIdx, statusIdx, true
	}
	return delimSpaces, -1, -1, false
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
