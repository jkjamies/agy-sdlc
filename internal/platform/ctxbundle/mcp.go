package ctxbundle

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// MCP server discovery statuses recorded on MCPServer.Status.
const (
	MCPStatusEnabled      = "enabled"
	MCPStatusDisabled     = "disabled"
	MCPStatusConnected    = "connected"
	MCPStatusDisconnected = "disconnected"
	MCPStatusUnknown      = "unknown"
)

// MCP server discovery sources recorded on MCPServer.Source.
const (
	MCPSourceStandalone = "standalone"
	MCPSourcePlugin     = "plugin"
)

var (
	mcpServerPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	mcpToolPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// ValidMCPServer reports whether name is a safe exact MCP server identifier without wildcards or path segments.
func ValidMCPServer(name string) bool {
	return mcpServerPattern.MatchString(name) && !strings.Contains(name, "..")
}

// ValidMCPTool reports whether name is a safe exact MCP tool identifier without wildcards or path segments.
func ValidMCPTool(name string) bool {
	return mcpToolPattern.MatchString(name) && !strings.Contains(name, "..")
}

// ParseMCPTool splits and validates an exact "<server>/<tool>" MCP tool specifier, rejecting wildcards.
func ParseMCPTool(spec string) (server, tool string, ok bool) {
	srv, tl, found := strings.Cut(spec, "/")
	if !found || !ValidMCPServer(srv) || !ValidMCPTool(tl) {
		return "", "", false
	}
	return srv, tl, true
}

// MCPConfig configures opt-in exact MCP server/tool allowlists for context hydration.
type MCPConfig struct {
	Servers []MCPServerConfig `json:"servers,omitempty"`
}

// MCPServerConfig lists the exact enabled tools for one MCP server.
type MCPServerConfig struct {
	Name  string   `json:"name"`
	Tools []string `json:"tools,omitempty"`
}

// IsEmpty reports whether m enables no MCP servers or tools.
func (m MCPConfig) IsEmpty() bool {
	return len(m.Servers) == 0
}

// Validate checks that m contains only unique valid servers and non-empty unique valid tool names.
func (m MCPConfig) Validate() error {
	var errs []error
	seenSrv := make(map[string]bool, len(m.Servers))
	for i, srv := range m.Servers {
		if !ValidMCPServer(srv.Name) {
			errs = append(errs, fmt.Errorf("hydrator mcp server[%d] name is invalid", i))
			continue
		}
		if seenSrv[srv.Name] {
			errs = append(errs, fmt.Errorf("hydrator mcp server[%d] is duplicated", i))
			continue
		}
		seenSrv[srv.Name] = true
		if len(srv.Tools) == 0 {
			errs = append(errs, fmt.Errorf("hydrator mcp server[%d] must list at least one tool", i))
			continue
		}
		seenTool := make(map[string]bool, len(srv.Tools))
		for j, tl := range srv.Tools {
			if !ValidMCPTool(tl) {
				errs = append(errs, fmt.Errorf("hydrator mcp server[%d] tool[%d] is invalid", i, j))
				continue
			}
			if seenTool[tl] {
				errs = append(errs, fmt.Errorf("hydrator mcp server[%d] tool[%d] is duplicated", i, j))
				continue
			}
			seenTool[tl] = true
		}
	}
	return errors.Join(errs...)
}

// EnabledTools returns the sorted deduplicated list of enabled "<server>/<tool>" specs.
func (m MCPConfig) EnabledTools() []string {
	if len(m.Servers) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, srv := range m.Servers {
		if !ValidMCPServer(srv.Name) {
			continue
		}
		for _, tl := range srv.Tools {
			if !ValidMCPTool(tl) {
				continue
			}
			spec := srv.Name + "/" + tl
			if !seen[spec] {
				seen[spec] = true
				out = append(out, spec)
			}
		}
	}
	slices.Sort(out)
	return out
}

// HasTool reports whether server/tool is enabled in m.
func (m MCPConfig) HasTool(server, tool string) bool {
	for _, srv := range m.Servers {
		if srv.Name != server {
			continue
		}
		if slices.Contains(srv.Tools, tool) {
			return true
		}
	}
	return false
}

// Count returns the total number of enabled MCP tools across all servers in m.
func (m MCPConfig) Count() int {
	n := 0
	for _, srv := range m.Servers {
		n += len(srv.Tools)
	}
	return n
}

// BuildMCPConfig validates, deduplicates, and sorts exact "<server>/<tool>" specs into an MCPConfig.
func BuildMCPConfig(specs []string) (MCPConfig, error) {
	if len(specs) == 0 {
		return MCPConfig{}, nil
	}
	byServer := map[string]map[string]bool{}
	for i, raw := range specs {
		srv, tl, ok := ParseMCPTool(raw)
		if !ok {
			return MCPConfig{}, fmt.Errorf("invalid hydrator MCP tool at index %d (want exact server/tool without wildcards)", i)
		}
		if byServer[srv] == nil {
			byServer[srv] = map[string]bool{}
		}
		byServer[srv][tl] = true
	}
	servers := make([]string, 0, len(byServer))
	for srv := range byServer {
		servers = append(servers, srv)
	}
	slices.Sort(servers)
	out := make([]MCPServerConfig, 0, len(servers))
	for _, srv := range servers {
		tools := make([]string, 0, len(byServer[srv]))
		for tl := range byServer[srv] {
			tools = append(tools, tl)
		}
		slices.Sort(tools)
		out = append(out, MCPServerConfig{Name: srv, Tools: tools})
	}
	return MCPConfig{Servers: out}, nil
}

// MCPCatalog is the sanitized, cached catalog of discovered standalone and plugin MCP servers and tools.
type MCPCatalog struct {
	Version        int         `json:"version"`
	SyncedAt       time.Time   `json:"synced_at,omitzero"`
	Servers        []MCPServer `json:"servers,omitempty"`
	StaleCacheDirs int         `json:"stale_cache_dirs,omitempty"`
	Warnings       []string    `json:"warnings,omitempty"`
}

// MCPServer describes one discovered standalone or plugin-bundled MCP server without commands, URLs, or secrets.
type MCPServer struct {
	Name      string    `json:"name"`
	Source    string    `json:"source"` // MCPSourceStandalone or MCPSourcePlugin
	Plugin    string    `json:"plugin,omitempty"`
	Transport string    `json:"transport,omitempty"`
	Status    string    `json:"status,omitempty"`
	Cached    bool      `json:"cached"`
	Tools     []MCPTool `json:"tools,omitempty"`
}

// MCPTool describes one cached tool schema belonging to an active MCP server.
type MCPTool struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	ReadOnlyHint bool   `json:"read_only_hint,omitempty"`
}

// StandaloneCount returns the number of standalone MCP servers in c.
func (c MCPCatalog) StandaloneCount() int {
	n := 0
	for _, srv := range c.Servers {
		if srv.Source != MCPSourcePlugin {
			n++
		}
	}
	return n
}

// PluginCount returns the number of plugin-bundled MCP servers in c.
func (c MCPCatalog) PluginCount() int {
	n := 0
	for _, srv := range c.Servers {
		if srv.Source == MCPSourcePlugin {
			n++
		}
	}
	return n
}

// ToolCount returns the total number of cached tools across all servers in c.
func (c MCPCatalog) ToolCount() int {
	n := 0
	for _, srv := range c.Servers {
		n += len(srv.Tools)
	}
	return n
}
