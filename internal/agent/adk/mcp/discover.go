package mcp

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultDiscoverTimeout = 15 * time.Second
	maxDescriptionRunes    = 160
	maxToolsPerServer      = 512
)

var (
	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	urlTokenRE   = regexp.MustCompile(`(?i)https?://[^\s<>"'` + "`" + `]+`)
)

// Discoverer inspects the standalone adk-mcp.json registry, connects to each
// enabled MCP server with a bounded timeout, and lists its tools into a
// secret-free ctxbundle.MCPCatalog.
type Discoverer struct {
	ConfigPath   string
	Timeout      time.Duration
	Now          func() time.Time
	TransportFor func(name string, cfg ServerConfig) (mcp.Transport, error)
}

// Discover loads adk-mcp.json and queries each enabled server's tools.
// A missing adk-mcp.json returns an empty catalog with a warning; malformed
// JSON or weak permissions fail closed with an error. An unreachable server is
// recorded with status "disconnected" and cached=false while healthy servers
// continue to be cataloged.
func (d Discoverer) Discover(ctx context.Context) (ctxbundle.MCPCatalog, error) {
	if err := ctx.Err(); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	now := time.Now().UTC()
	if d.Now != nil {
		now = d.Now().UTC()
	}
	reg, exists, err := LoadRegistry(d.ConfigPath)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	if !exists {
		return ctxbundle.MCPCatalog{
			Version:  1,
			SyncedAt: now,
			Warnings: []string{"adk-mcp.json not found; no ADK MCP servers configured"},
		}, nil
	}

	timeout := d.Timeout
	if timeout <= 0 {
		timeout = defaultDiscoverTimeout
	}
	names := make([]string, 0, len(reg.Servers))
	for name := range reg.Servers {
		names = append(names, name)
	}
	slices.Sort(names)

	var (
		servers  []ctxbundle.MCPServer
		warnings []string
	)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return ctxbundle.MCPCatalog{}, err
		}
		cfg := reg.Servers[name]
		if cfg.Disabled {
			continue
		}
		meta := ctxbundle.MCPServer{
			Name:      name,
			Source:    ctxbundle.MCPSourceStandalone,
			Transport: cfg.TransportKind(),
		}
		tools, srvWarnings, err := d.discoverServer(ctx, name, cfg, timeout)
		warnings = append(warnings, srvWarnings...)
		if err != nil {
			if ctx.Err() != nil {
				return ctxbundle.MCPCatalog{}, ctx.Err()
			}
			meta.Status = ctxbundle.MCPStatusDisconnected
			meta.Cached = false
			warnings = append(warnings, fmt.Sprintf("server %s: %s", name, scrubError(err)))
		} else {
			meta.Status = ctxbundle.MCPStatusConnected
			meta.Tools = tools
			meta.Cached = len(tools) > 0
		}
		servers = append(servers, meta)
	}

	return ctxbundle.MCPCatalog{
		Version:  1,
		SyncedAt: now,
		Servers:  servers,
		Warnings: warnings,
	}, nil
}

func (d Discoverer) discoverServer(ctx context.Context, name string, cfg ServerConfig, timeout time.Duration) ([]ctxbundle.MCPTool, []string, error) {
	srvCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		tr  mcp.Transport
		err error
	)
	if d.TransportFor != nil {
		tr, err = d.TransportFor(name, cfg)
	} else {
		tr, err = buildTransport(srvCtx, cfg)
	}
	if err != nil {
		return nil, nil, err
	}

	client := mcp.NewClient(&mcp.Implementation{
		Name:    "agy-sdlc",
		Version: "1.0.0",
	}, nil)
	cs, err := client.Connect(srvCtx, tr, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = cs.Close() }()

	seen := map[string]bool{}
	var (
		tools    []ctxbundle.MCPTool
		warnings []string
	)
	count := 0
	for t, listErr := range cs.Tools(srvCtx, nil) {
		if listErr != nil {
			return nil, warnings, fmt.Errorf("list tools: %w", listErr)
		}
		if t == nil {
			continue
		}
		count++
		if count > maxToolsPerServer {
			warnings = append(warnings, fmt.Sprintf("server %s: truncated tool list at %d tools", name, maxToolsPerServer))
			break
		}
		toolName := strings.TrimSpace(t.Name)
		if !ctxbundle.ValidMCPTool(toolName) || len(secretscan.Found(toolName)) > 0 {
			warnings = append(warnings, fmt.Sprintf("server %s: skipped invalid or credential-shaped tool name", name))
			continue
		}
		if seen[toolName] {
			continue
		}
		seen[toolName] = true
		desc, fullDesc, withheld := sanitizeDescription(t.Description)
		readOnly := !withheld && ctxbundle.ClassifyReadOnlyHint(toolName, fullDesc)
		tools = append(tools, ctxbundle.MCPTool{
			Name:         toolName,
			Description:  desc,
			ReadOnlyHint: readOnly,
		})
	}
	slices.SortFunc(tools, func(a, b ctxbundle.MCPTool) int {
		return strings.Compare(a.Name, b.Name)
	})
	return tools, warnings, nil
}

func sanitizeDescription(s string) (clipped, full string, withheld bool) {
	s = ansiEscapeRE.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "", "", false
	}
	s = stripURLsInText(s)
	if len(secretscan.Found(s)) > 0 {
		return "[description withheld: matched credential pattern]", "", true
	}
	return clipRunes(s, maxDescriptionRunes), s, false
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
