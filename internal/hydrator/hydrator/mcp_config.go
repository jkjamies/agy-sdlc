package hydrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	maxMCPConfigBytes      = 2 << 20
	maxMCPToolSchemaBytes  = 512 << 10
	maxMCPTotalSchemaFiles = 4096
	maxMCPTotalSchemaBytes = 32 << 20
	maxMCPCatalogBytes     = 4 << 20
)

// MCPCatalogPath returns the canonical 0600 cache path for discovered MCP tools under ownDir.
func MCPCatalogPath(ownDir string) string {
	return filepath.Join(ownDir, "hydrator-mcp.json")
}

type mcpSchemaBudget struct {
	maxFiles  int
	maxBytes  int64
	readFiles int
	readBytes int64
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
		if err := scanStaleSchemaRoot(ctx, rootPath, known, seenStale, budget); err != nil {
			return 0, err
		}
	}
	return len(seenStale), nil
}

func scanStaleSchemaRoot(ctx context.Context, rootPath string, known, seenStale map[string]bool, budget *mcpSchemaBudget) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, rerr := f.ReadDir(256)
		for _, ent := range entries {
			budget.readFiles++
			if budget.readFiles > budget.maxFiles {
				return fmt.Errorf("mcp schema scan exceeded %d entries", budget.maxFiles)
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
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

func loadServerTools(ctx context.Context, roots []string, serverName string, filter mcpToolFilter, budget *mcpSchemaBudget) ([]ctxbundle.MCPTool, error) {
	byName := map[string]ctxbundle.MCPTool{}
	for _, rootPath := range roots {
		if err := loadServerToolsFromRoot(ctx, rootPath, serverName, filter, budget, byName); err != nil {
			return nil, err
		}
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

func loadServerToolsFromRoot(ctx context.Context, rootPath, serverName string, filter mcpToolFilter, budget *mcpSchemaBudget, byName map[string]ctxbundle.MCPTool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cacheRoot, err := os.OpenRoot(rootPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			return nil
		}
		return err
	}
	root, err := cacheRoot.OpenRoot(serverName)
	_ = cacheRoot.Close()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			return nil
		}
		return err
	}
	defer root.Close()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, rerr := f.ReadDir(256)
		for _, ent := range entries {
			budget.readFiles++
			if budget.readFiles > budget.maxFiles {
				return fmt.Errorf("mcp schema scan exceeded %d entries", budget.maxFiles)
			}
			if ent.IsDir() || filepath.Ext(ent.Name()) != ".json" {
				continue
			}
			tl, ok, err := readOneToolSchema(root, ent.Name(), filter, budget)
			if err != nil {
				return err
			}
			if ok {
				if _, exists := byName[tl.Name]; !exists {
					byName[tl.Name] = tl
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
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
		switch {
		case schema.Annotations != nil && schema.Annotations.DestructiveHint != nil && *schema.Annotations.DestructiveHint:
			readOnly = false
		case schema.Annotations != nil && schema.Annotations.ReadOnlyHint != nil:
			readOnly = *schema.Annotations.ReadOnlyHint
		default:
			readOnly = ClassifyReadOnlyHint(toolName, fullDesc)
		}
	}
	return ctxbundle.MCPTool{
		Name:         toolName,
		Description:  desc,
		ReadOnlyHint: readOnly,
	}, true, nil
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
