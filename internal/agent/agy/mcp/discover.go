package mcp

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
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	defaultDiscoverTimeout = 30 * time.Second
	listGraceTimeout       = 5 * time.Second
	maxConfigBytes         = 2 << 20
	maxListOutputBytes     = 2 << 20
	maxListStderrBytes     = 8 << 10
	maxToolSchemaBytes     = 512 << 10
	maxTotalSchemaFiles    = 4096
	maxTotalSchemaBytes    = 32 << 20
	maxDescriptionRunes    = 160
)

var (
	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	multiSpaceRE = regexp.MustCompile(`\s{2,}`)
	urlTokenRE   = regexp.MustCompile(`(?i)https?://[^\s<>"'` + "`" + `]+`)
)

// Discoverer discovers active standalone and plugin-bundled Antigravity MCP
// servers and intersects them with cached local tool schemas without storing
// commands, URLs, headers, env values, or credentials.
type Discoverer struct {
	Bin            string
	HomeDir        string
	Timeout        time.Duration
	Now            func() time.Time
	maxListBytes   int
	maxSchemaFiles int
	maxSchemaBytes int64
}

type schemaBudget struct {
	maxFiles  int
	maxBytes  int64
	readFiles int
	readBytes int64
}

type discoveredServer struct {
	meta     ctxbundle.MCPServer
	disabled bool
	filter   toolFilter
	collided bool
}

// Discover inspects active standalone and plugin-bundled MCP configurations and
// intersects them with cached tool schemas under ~/.gemini/antigravity-cli/mcp/
// and ~/.gemini/antigravity/mcp/.
func (d Discoverer) Discover(ctx context.Context) (ctxbundle.MCPCatalog, error) {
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
		timeout = defaultDiscoverTimeout
	}
	now := time.Now().UTC()
	if d.Now != nil {
		now = d.Now().UTC()
	}

	var warnings []string
	servers := map[string]*discoveredServer{}

	standaloneCfgPath := filepath.Join(home, ".gemini", "config", "mcp_config.json")
	standaloneEntries, standaloneErr := readConfigFile(standaloneCfgPath)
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
		if blockedPlugins[pluginName] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return ctxbundle.MCPCatalog{}, err
		}
		cfgPath := filepath.Join(pluginsRoot, pluginName, "mcp_config.json")
		entries, err := readConfigFile(cfgPath)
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

	schemaRoots := []string{
		filepath.Join(home, ".gemini", "antigravity-cli", "mcp"),
		filepath.Join(home, ".gemini", "antigravity", "mcp"),
	}
	budget := &schemaBudget{
		maxFiles: d.maxSchemaFiles,
		maxBytes: d.maxSchemaBytes,
	}
	if budget.maxFiles <= 0 {
		budget.maxFiles = maxTotalSchemaFiles
	}
	if budget.maxBytes <= 0 {
		budget.maxBytes = maxTotalSchemaBytes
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

func (d Discoverer) runListCommand(ctx context.Context, bin, home string, timeout time.Duration, args ...string) ([]byte, error) {
	if _, err := exec.LookPath(bin); err != nil {
		return nil, err
	}
	workDir, err := os.MkdirTemp("", "sdlc-mcp-discover-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, bin, args...)
	cmd.Dir = workDir
	cmd.Env = proc.CleanEnv("HOME=" + home)
	proc.Group(cmd, listGraceTimeout)

	maxBytes := d.maxListBytes
	if maxBytes <= 0 {
		maxBytes = maxListOutputBytes
	}
	stdout := &limitedBuffer{max: maxBytes}
	stderr := &limitedBuffer{max: maxListStderrBytes}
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

type cliRow struct {
	transport string
	status    string
}

func (d Discoverer) runMCPList(ctx context.Context, bin, home string, timeout time.Duration) (map[string]cliRow, error) {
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

func parseMCPListTable(raw string) (map[string]cliRow, bool) {
	cleaned := ansiEscapeRE.ReplaceAllString(raw, "")
	out := map[string]cliRow{}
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
		if nameIdx >= len(fields) || statusIdx >= len(fields) {
			return nil, false
		}
		name := fields[nameIdx]
		if !ctxbundle.ValidMCPServer(name) {
			continue
		}
		var rawType string
		if typeIdx >= 0 && typeIdx < len(fields) {
			rawType = fields[typeIdx]
		}
		rawStatus := fields[statusIdx]
		out[name] = cliRow{
			transport: normalizeTransport(rawType),
			status:    normalizeStatus(rawStatus),
		}
	}
	return out, foundHeader || emptyConfirmed
}

func (d Discoverer) listPlugins(ctx context.Context, bin, home string, timeout time.Duration) (enabled, disabled []string, err error) {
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
			return nil, nil, false
		}
		if enabled, known := parsePluginStatus(fields[statusIdx]); known {
			add(fields[nameIdx], enabled)
		} else {
			add(fields[nameIdx], false)
		}
	}
	if !foundHeader && !sawInstalledHeader {
		return nil, nil, false
	}
	return sortedBoolKeys(enSet), sortedBoolKeys(disSet), true
}

func parsePluginStatus(raw string) (enabled, known bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(s, "disabled"), s == "off", s == "false", s == "inactive":
		return false, true
	case s == "enabled", s == "active", s == "ready", s == "connected", s == "ok", s == "true", s == "on":
		return true, true
	default:
		return false, false
	}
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
		isEnabled := false
		if it.Enabled != nil {
			isEnabled = *it.Enabled
		} else if en, known := parsePluginStatus(it.Status); known {
			isEnabled = en
		}
		if isEnabled {
			enSet[name] = true
		} else {
			disSet[name] = true
		}
	}
	return sortedBoolKeys(enSet), sortedBoolKeys(disSet), true
}

type configEntry struct {
	transport string
	disabled  bool
	filter    toolFilter
}

func (e configEntry) initialStatus(defaultStatus string) string {
	if e.disabled {
		return ctxbundle.MCPStatusDisabled
	}
	return defaultStatus
}

type toolFilter struct {
	hasAllowed bool
	allowed    map[string]bool
	disabled   map[string]bool
}

func (f toolFilter) permits(toolName string) bool {
	if f.disabled[toolName] {
		return false
	}
	if f.hasAllowed && !f.allowed[toolName] {
		return false
	}
	return true
}

type rawConfig struct {
	MCPServers map[string]rawServer `json:"mcpServers"`
}

type rawServer struct {
	Command       string    `json:"command"`
	ServerURL     string    `json:"serverUrl"`
	URL           string    `json:"url"`
	Disabled      bool      `json:"disabled"`
	Enabled       *bool     `json:"enabled"`
	DisabledTools []string  `json:"disabledTools"`
	EnabledTools  *[]string `json:"enabledTools"`
}

func readConfigFile(path string) (map[string]configEntry, error) {
	raw, exists, err := readRegularLimited(path, maxConfigBytes)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, nil
	}
	var parsed rawConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	out := make(map[string]configEntry, len(parsed.MCPServers))
	seen := make(map[string]bool, len(parsed.MCPServers))
	for rawName, srv := range parsed.MCPServers {
		name := strings.TrimSpace(rawName)
		if !ctxbundle.ValidMCPServer(name) {
			continue
		}
		if seen[name] {
			return nil, fmt.Errorf("ambiguous duplicate MCP server %q after trimming", name)
		}
		seen[name] = true
		transport := ""
		if strings.TrimSpace(srv.ServerURL) != "" || strings.TrimSpace(srv.URL) != "" {
			transport = "http"
		} else if strings.TrimSpace(srv.Command) != "" {
			transport = "stdio"
		}
		disabled := srv.Disabled || (srv.Enabled != nil && !*srv.Enabled)
		filter := toolFilter{}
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
		out[name] = configEntry{
			transport: transport,
			disabled:  disabled,
			filter:    filter,
		}
	}
	return out, nil
}

func countStaleSchemaDirs(ctx context.Context, roots []string, known map[string]bool, budget *schemaBudget) (int, error) {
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

func loadServerTools(ctx context.Context, roots []string, serverName string, filter toolFilter, budget *schemaBudget) ([]ctxbundle.MCPTool, error) {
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
		inRoot := map[string]ctxbundle.MCPTool{}
		conflictedInRoot := map[string]bool{}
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
					if prev, exists := inRoot[tl.Name]; exists && prev != tl {
						conflictedInRoot[tl.Name] = true
					} else {
						inRoot[tl.Name] = tl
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
		for name, tl := range inRoot {
			if conflictedInRoot[name] {
				continue
			}
			if _, exists := byName[name]; !exists {
				byName[name] = tl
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

func readOneToolSchema(root *os.Root, filename string, filter toolFilter, budget *schemaBudget) (ctxbundle.MCPTool, bool, error) {
	info, err := root.Lstat(filename)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ctxbundle.MCPTool{}, false, nil
		}
		return ctxbundle.MCPTool{}, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxToolSchemaBytes {
		return ctxbundle.MCPTool{}, false, nil
	}
	remaining := budget.maxBytes - budget.readBytes
	if remaining <= 0 || info.Size() > remaining {
		return ctxbundle.MCPTool{}, false, fmt.Errorf("mcp schema scan exceeded %d bytes", budget.maxBytes)
	}
	readLimit := min(int64(maxToolSchemaBytes), remaining)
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
	if int64(len(raw)) > maxToolSchemaBytes {
		return ctxbundle.MCPTool{}, false, nil
	}

	var schema struct {
		Name        string `json:"name"`
		Description string `json:"description"`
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
	desc, fullDesc, withheld := sanitizeDescription(schema.Description)
	return ctxbundle.MCPTool{
		Name:         toolName,
		Description:  desc,
		ReadOnlyHint: !withheld && ctxbundle.ClassifyReadOnlyHint(toolName, fullDesc),
	}, true, nil
}

func sanitizeDescription(raw string) (clipped, full string, withheld bool) {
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
	return clipRunes(cleaned, maxDescriptionRunes), cleaned, false
}

func credentialURLRules(s string) []string {
	rules := secretscan.Found(s)
	if ctxbundle.URLUserinfo(s) && !slices.Contains(rules, "url-userinfo") {
		rules = append(rules, "url-userinfo")
	}
	return rules
}

func withheldRules(rules []string) string {
	return fmt.Sprintf("[credential withheld: %s]", strings.Join(rules, ", "))
}

func redactText(s string) string {
	if rules := credentialURLRules(s); len(rules) > 0 {
		return withheldRules(rules)
	}
	return s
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

func openVerifiedRegular(root *os.Root, name string, info fs.FileInfo) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !got.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if !os.SameFile(info, got) {
		_ = f.Close()
		return nil, fmt.Errorf("%s changed while it was read", name)
	}
	return f, nil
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
