// Package ctxbundle defines the serializable hydrated context contract shared across the orchestrator, planner, and worker.
package ctxbundle

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Default size and count limits for native context hydration.
const (
	DefaultMaxFileBytes       int64 = 50 << 20
	DefaultMaxTotalBytes      int64 = 200 << 20
	DefaultMaxFiles                 = 25
	DefaultMaxTokens          int64 = 500_000
	DefaultMaxInlineBytes           = 48 << 10
	DefaultMaxStagedTextBytes int64 = 8 << 20
	DefaultMaxScanBytes       int64 = 64 << 20
	MaxAllowedFileBytes       int64 = 500 << 20
	MaxInlineJSONBytes              = 64 << 10
)

// Upper bounds for configurable hydrator attachment and token limits.
const (
	MaxConfigFileMB  = 500
	MaxConfigTotalMB = 2000
	MaxConfigFiles   = 200
	MaxConfigTokens  = 10_000_000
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

const (
	inlineBodyClipBytes    = 512
	inlineBodyTightBytes   = 120
	attachmentSHAPrefixLen = 12
	maxAttachmentNameLen   = 128
	maxAttachmentExtLen    = 12
)

var (
	recordIDPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	attachmentNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	sha256Pattern         = regexp.MustCompile(`^[0-9a-f]{64}$`)
	rawURLPattern         = regexp.MustCompile(`https://[^\s<>"'` + "`" + `]+`)
	schemeStartPattern    = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://`)
	mcpServerPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	mcpToolPattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// URLUserinfo reports whether raw is a URL with embedded credentials or contains
// any inline scheme://user@ URL.
func URLUserinfo(raw string) bool {
	if strings.IndexByte(raw, '@') < 0 {
		return false
	}
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.User != nil {
		return true
	}
	for _, span := range schemeStartPattern.FindAllStringIndex(raw, -1) {
		rest := raw[span[1]:]
		if end := strings.IndexFunc(rest, isAuthorityBoundary); end >= 0 {
			rest = rest[:end]
		}
		if authorityHasUserinfo(raw[span[0]:span[1]], rest) {
			return true
		}
	}
	return false
}

func isAuthorityBoundary(r rune) bool {
	return r <= ' ' || r == 0x7f || strings.ContainsRune("/?#<>\"`\\", r)
}

func authorityHasUserinfo(scheme, auth string) bool {
	tryAt := func(at int) bool {
		if at < 0 {
			return false
		}
		host := trimTrailingHostJunk(auth[at+1:])
		if host == "" {
			return false
		}
		u, err := url.Parse(scheme + auth[:at+1] + host)
		return err == nil && u.User != nil
	}
	first := strings.IndexByte(auth, '@')
	if tryAt(first) {
		return true
	}
	if last := strings.LastIndexByte(auth, '@'); last > first {
		return tryAt(last)
	}
	return false
}

func trimOptionalPort(s string, portStart int) int {
	if portStart >= len(s) || s[portStart] != ':' {
		return portStart
	}
	end := portStart + 1
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end > portStart+1 {
		return end
	}
	return portStart
}

func trimTrailingHostJunk(host string) string {
	if strings.HasPrefix(host, "[") {
		closeIdx := strings.IndexByte(host, ']')
		if closeIdx < 0 {
			return ""
		}
		return host[:trimOptionalPort(host, closeIdx+1)]
	}
	if idx := strings.IndexAny(host, "()[]'\",;!?"); idx >= 0 {
		host = host[:idx]
	}
	if colon := strings.IndexByte(host, ':'); colon >= 0 {
		return host[:trimOptionalPort(host, colon)]
	}
	return host
}

func scrubUserinfo(s string) string {
	if URLUserinfo(s) {
		return "[credential withheld: url-userinfo]"
	}
	return s
}

// Limits bounds attachment downloads, secret scanning, MCP token usage, and inline prompt context.
type Limits struct {
	MaxFileBytes       int64
	MaxTotalBytes      int64
	MaxFiles           int
	MaxTokens          int64
	MaxInlineBytes     int
	MaxStagedTextBytes int64
	MaxScanBytes       int64
}

// DefaultLimits returns the enterprise default hydration bounds.
func DefaultLimits() Limits {
	return Limits{
		MaxFileBytes:       DefaultMaxFileBytes,
		MaxTotalBytes:      DefaultMaxTotalBytes,
		MaxFiles:           DefaultMaxFiles,
		MaxTokens:          DefaultMaxTokens,
		MaxInlineBytes:     DefaultMaxInlineBytes,
		MaxStagedTextBytes: DefaultMaxStagedTextBytes,
		MaxScanBytes:       DefaultMaxScanBytes,
	}
}

// Config configures context hydration in orchestrator.json.
type Config struct {
	Limits LimitsConfig `json:"limits,omitzero"`
	MCP    MCPConfig    `json:"mcp,omitzero"`
}

// LimitsConfig overrides default per-file, per-record, and MCP token limits.
type LimitsConfig struct {
	MaxFileMB  int   `json:"max_file_mb,omitempty"`
	MaxTotalMB int   `json:"max_total_mb,omitempty"`
	MaxFiles   int   `json:"max_files,omitempty"`
	MaxTokens  int64 `json:"max_tokens,omitempty"`
}

// IsDefault reports whether c matches all built-in defaults.
func (c Config) IsDefault() bool {
	return c.Limits.MaxFileMB == 0 &&
		c.Limits.MaxTotalMB == 0 &&
		c.Limits.MaxFiles == 0 &&
		c.Limits.MaxTokens == 0 &&
		c.MCP.IsEmpty()
}

// EffectiveLimits returns the resolved byte, count, and token limits for c.
func (c Config) EffectiveLimits() Limits {
	l := DefaultLimits()
	if c.Limits.MaxFileMB > 0 {
		l.MaxFileBytes = int64(c.Limits.MaxFileMB) << 20
	}
	if c.Limits.MaxTotalMB > 0 {
		l.MaxTotalBytes = int64(c.Limits.MaxTotalMB) << 20
	}
	if c.Limits.MaxFiles > 0 {
		l.MaxFiles = c.Limits.MaxFiles
	}
	if c.Limits.MaxTokens > 0 {
		l.MaxTokens = c.Limits.MaxTokens
	}
	return l
}

// Validate checks configured limits and MCP allowlists for valid bounds and consistency.
func (c Config) Validate() error {
	var errs []error
	if c.Limits.MaxFileMB < 0 || c.Limits.MaxFileMB > MaxConfigFileMB {
		errs = append(errs, fmt.Errorf("hydrator max_file_mb %d must be between 0 and %d", c.Limits.MaxFileMB, MaxConfigFileMB))
	}
	if c.Limits.MaxTotalMB < 0 || c.Limits.MaxTotalMB > MaxConfigTotalMB {
		errs = append(errs, fmt.Errorf("hydrator max_total_mb %d must be between 0 and %d", c.Limits.MaxTotalMB, MaxConfigTotalMB))
	}
	if c.Limits.MaxFiles < 0 || c.Limits.MaxFiles > MaxConfigFiles {
		errs = append(errs, fmt.Errorf("hydrator max_files %d must be between 0 and %d", c.Limits.MaxFiles, MaxConfigFiles))
	}
	if c.Limits.MaxTokens < 0 || c.Limits.MaxTokens > MaxConfigTokens {
		errs = append(errs, fmt.Errorf("hydrator max_tokens %d must be between 0 and %d", c.Limits.MaxTokens, MaxConfigTokens))
	}
	if c.Limits.MaxFileMB > 0 && c.Limits.MaxTotalMB > 0 && c.Limits.MaxTotalMB < c.Limits.MaxFileMB {
		errs = append(errs, fmt.Errorf("hydrator max_total_mb (%d) must be at least max_file_mb (%d)", c.Limits.MaxTotalMB, c.Limits.MaxFileMB))
	}
	if err := c.MCP.Validate(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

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

// Bundle is the serializable hydrated context carried across orchestrator, planner, and worker.
type Bundle struct {
	Version         int          `json:"version"`
	RecordID        string       `json:"record_id,omitempty"`
	Updated         time.Time    `json:"updated,omitzero"`
	MCPFingerprint  string       `json:"mcp_fingerprint,omitempty"`
	Items           []Item       `json:"items,omitempty"`
	Attachments     []Attachment `json:"attachments,omitempty"`
	UnresolvedLinks []Link       `json:"unresolved_links,omitempty"`
	Warnings        []string     `json:"warnings,omitempty"`
}

// Item is one hydrated text entry such as a comment, linked issue, parent, remote link, or MCP lookup.
type Item struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Source     string    `json:"source,omitempty"`
	Title      string    `json:"title,omitempty"`
	URL        string    `json:"url,omitempty"`
	Ref        string    `json:"ref,omitempty"`
	Author     string    `json:"author,omitempty"`
	Created    time.Time `json:"created,omitzero"`
	Body       string    `json:"body,omitempty"`
	StagedFile string    `json:"staged_file,omitempty"`
	Truncated  bool      `json:"truncated,omitempty"`
}

// Attachment describes one staged or skipped ticket attachment.
type Attachment struct {
	Name          string `json:"name"`
	OrigName      string `json:"orig_name,omitempty"`
	SourceID      string `json:"source_id,omitempty"`
	Source        string `json:"source,omitempty"`
	MIME          string `json:"mime,omitempty"`
	Kind          string `json:"kind"`
	Size          int64  `json:"size,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	URL           string `json:"url,omitempty"`
	Summary       string `json:"summary,omitempty"`
	Fenced        bool   `json:"fenced,omitempty"`
	SkippedReason string `json:"skipped_reason,omitempty"`
}

// Link records an external URL discovered during hydration.
type Link struct {
	URL      string `json:"url"`
	Host     string `json:"host,omitempty"`
	Title    string `json:"title,omitempty"`
	Source   string `json:"source,omitempty"`
	Hydrated bool   `json:"hydrated,omitempty"`
	Warning  string `json:"warning,omitempty"`
}

// ValidRecordID reports whether id is safe for a context cache directory name.
func ValidRecordID(id string) bool { return recordIDPattern.MatchString(id) }

// ValidAttachmentName reports whether name is a safe lowercase staged attachment filename.
func ValidAttachmentName(name string) bool { return attachmentNamePattern.MatchString(name) }

// Empty reports whether b carries no hydrated items, attachments, unresolved links, or warnings.
func (b Bundle) Empty() bool {
	return len(b.Items) == 0 && len(b.Attachments) == 0 && len(b.UnresolvedLinks) == 0 && len(b.Warnings) == 0
}

// HasStagedAttachments reports whether b includes at least one downloadable staged attachment.
func (b Bundle) HasStagedAttachments() bool {
	for _, att := range b.Attachments {
		if att.Kind != "skipped" && att.SHA256 != "" && ValidAttachmentName(att.Name) {
			return true
		}
	}
	return false
}

// HasNonOverflowAttachments reports whether b includes at least one downloadable
// staged ticket attachment other than item-overflow markdown files.
func (b Bundle) HasNonOverflowAttachments() bool {
	for _, att := range b.Attachments {
		if strings.HasPrefix(att.SourceID, "overflow:") {
			continue
		}
		if att.Kind != "skipped" && att.SHA256 != "" && ValidAttachmentName(att.Name) {
			return true
		}
	}
	return false
}

// Clone returns a deep copy of b.
func (b Bundle) Clone() Bundle {
	cp := b
	cp.Items = slices.Clone(b.Items)
	cp.Attachments = slices.Clone(b.Attachments)
	cp.UnresolvedLinks = slices.Clone(b.UnresolvedLinks)
	cp.Warnings = slices.Clone(b.Warnings)
	return cp
}

// Validate verifies structural invariants and path-safe names in b.
func (b Bundle) Validate() error {
	var errs []error
	if b.Version != 0 && b.Version != 1 {
		errs = append(errs, fmt.Errorf("context version %d is unsupported", b.Version))
	}
	if b.RecordID != "" && !ValidRecordID(b.RecordID) {
		errs = append(errs, fmt.Errorf("context record_id %q is invalid", b.RecordID))
	}
	if b.MCPFingerprint != "" && !sha256Pattern.MatchString(b.MCPFingerprint) {
		errs = append(errs, fmt.Errorf("context mcp_fingerprint %q is invalid", b.MCPFingerprint))
	}
	seenAtt := map[string]bool{}
	hasStaged := false
	for i, att := range b.Attachments {
		if !ValidAttachmentName(att.Name) {
			errs = append(errs, fmt.Errorf("context attachment[%d] name %q is invalid", i, att.Name))
			continue
		}
		if seenAtt[att.Name] {
			errs = append(errs, fmt.Errorf("context attachment %q is duplicated", att.Name))
		}
		seenAtt[att.Name] = true
		if att.Size < 0 {
			errs = append(errs, fmt.Errorf("context attachment %q has negative size", att.Name))
		}
		if att.Kind != "skipped" {
			hasStaged = true
			if !sha256Pattern.MatchString(att.SHA256) {
				errs = append(errs, fmt.Errorf("context attachment %q sha256 %q is invalid", att.Name, att.SHA256))
			}
		}
	}
	if hasStaged && b.RecordID == "" {
		errs = append(errs, errors.New("context record_id is required when attachments are present"))
	}
	for i, it := range b.Items {
		if it.StagedFile != "" && !ValidAttachmentName(it.StagedFile) {
			errs = append(errs, fmt.Errorf("context item[%d] staged_file %q is invalid", i, it.StagedFile))
		}
	}
	return errors.Join(errs...)
}

// InlineBounded returns a clone of b trimmed to fit within maxBytes (clamped to
// MaxInlineJSONBytes) without dropping accepted user attachment manifests. If
// accepted user attachment manifests alone exceed maxBytes even after removing
// optional metadata, all accepted user attachment manifests are preserved so
// callers can handle the oversize condition explicitly.
func (b Bundle) InlineBounded(maxBytes int) Bundle {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInlineBytes
	}
	if maxBytes > MaxInlineJSONBytes {
		maxBytes = MaxInlineJSONBytes
	}
	cp := b.Clone()
	if cp.Version == 0 {
		cp.Version = 1
	}
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	for i := range cp.Items {
		if len(cp.Items[i].Body) > inlineBodyClipBytes {
			cp.Items[i].Body = clipUTF8(cp.Items[i].Body, inlineBodyClipBytes) + "…"
			cp.Items[i].Truncated = true
		}
	}
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	for i := range cp.Items {
		if cp.Items[i].StagedFile != "" {
			if cp.Items[i].Body != "" {
				cp.Items[i].Body = ""
				cp.Items[i].Truncated = true
			}
		} else if len(cp.Items[i].Body) > inlineBodyTightBytes {
			cp.Items[i].Body = clipUTF8(cp.Items[i].Body, inlineBodyTightBytes) + "…"
			cp.Items[i].Truncated = true
		}
	}
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	for i := range cp.Attachments {
		if strings.HasPrefix(cp.Attachments[i].SourceID, "overflow:") {
			cp.Attachments[i].Summary = ""
		}
	}
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	for len(cp.Items) > 0 && encodedSize(cp) > maxBytes {
		dropped := cp.Items[len(cp.Items)-1]
		cp.Items = cp.Items[:len(cp.Items)-1]
		if dropped.StagedFile != "" {
			stillUsed := slices.ContainsFunc(cp.Items, func(it Item) bool { return it.StagedFile == dropped.StagedFile })
			if !stillUsed {
				cp.Attachments = slices.DeleteFunc(cp.Attachments, func(att Attachment) bool {
					return strings.HasPrefix(att.SourceID, "overflow:") && att.Name == dropped.StagedFile
				})
			}
		}
	}
	for len(cp.UnresolvedLinks) > 0 && encodedSize(cp) > maxBytes {
		cp.UnresolvedLinks = cp.UnresolvedLinks[:len(cp.UnresolvedLinks)-1]
	}
	for len(cp.Warnings) > 0 && encodedSize(cp) > maxBytes {
		cp.Warnings = cp.Warnings[:len(cp.Warnings)-1]
	}
	for encodedSize(cp) > maxBytes {
		idx := -1
		for i := len(cp.Attachments) - 1; i >= 0; i-- {
			if strings.HasPrefix(cp.Attachments[i].SourceID, "overflow:") {
				idx = i
				break
			}
		}
		if idx < 0 {
			break
		}
		removed := cp.Attachments[idx].Name
		cp.Attachments = append(cp.Attachments[:idx], cp.Attachments[idx+1:]...)
		for i := range cp.Items {
			if cp.Items[i].StagedFile == removed {
				cp.Items[i].StagedFile = ""
			}
		}
	}
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	cp.Attachments = slices.DeleteFunc(cp.Attachments, func(att Attachment) bool {
		return att.Kind == "skipped"
	})
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	for i := range cp.Attachments {
		cp.Attachments[i].Summary = ""
		cp.Attachments[i].URL = ""
		cp.Attachments[i].Source = ""
		cp.Attachments[i].SourceID = ""
		cp.Attachments[i].SkippedReason = ""
	}
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	for i := range cp.Attachments {
		cp.Attachments[i].OrigName = ""
		cp.Attachments[i].MIME = ""
	}
	return cp
}

func encodedSize(v any) int {
	data, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(data)
}

func clipUTF8(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

var blockedArchiveExts = map[string]bool{
	".zip": true, ".tar": true, ".gz": true, ".tgz": true, ".7z": true,
	".rar": true, ".dmg": true, ".pkg": true, ".exe": true, ".msi": true,
	".bin": true, ".iso": true, ".jar": true, ".war": true, ".class": true,
	".so": true, ".dylib": true, ".dll": true, ".o": true,
}

var allowedTextExts = map[string]bool{
	".log": true, ".txt": true, ".json": true, ".har": true, ".yaml": true,
	".yml": true, ".xml": true, ".csv": true, ".tsv": true, ".md": true,
	".sql": true, ".html": true, ".htm": true, ".css": true, ".js": true,
	".ts": true, ".go": true, ".py": true, ".java": true, ".kt": true,
	".rb": true, ".rs": true, ".sh": true, ".stacktrace": true, ".out": true,
	".err": true, ".diff": true, ".patch": true, ".conf": true, ".ini": true,
	".toml": true, ".example": true,
}

// ClassifyAttachment determines the storage kind and whether origName with sniffedMIME may be staged.
func ClassifyAttachment(origName, sniffedMIME string) (kind string, allowed bool) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(origName)))
	if blockedArchiveExts[ext] {
		return "skipped", false
	}
	mime := strings.ToLower(strings.TrimSpace(strings.Split(sniffedMIME, ";")[0]))
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return "image", true
	case "application/pdf":
		return "pdf", true
	case "video/mp4", "video/quicktime", "video/webm":
		return "video", true
	case "audio/mpeg", "audio/wav", "audio/x-wav", "audio/mp4", "audio/ogg", "audio/webm":
		return "audio", true
	}
	if strings.HasPrefix(mime, "text/") || mime == "application/json" || mime == "application/xml" {
		if ext == "" || allowedTextExts[ext] || ext == ".env.example" {
			return "text", true
		}
		if mime == "text/plain" || mime == "text/csv" || mime == "text/markdown" {
			return "text", true
		}
	}
	if ext == ".mp4" || ext == ".mov" || ext == ".webm" {
		if strings.HasPrefix(mime, "video/") {
			return "video", true
		}
	}
	if ext == ".mp3" || ext == ".wav" || ext == ".m4a" {
		if strings.HasPrefix(mime, "audio/") {
			return "audio", true
		}
	}
	return "skipped", false
}

// SafeAttachmentName builds a deterministic lowercase filename safe for staging and socket transfer.
func SafeAttachmentName(shaHex, origName string) string {
	prefix := strings.ToLower(strings.TrimSpace(shaHex))
	if len(prefix) > attachmentSHAPrefixLen {
		prefix = prefix[:attachmentSHAPrefixLen]
	}
	if prefix == "" {
		prefix = "att"
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(origName)))
	ext := cleanExt(filepath.Ext(base))
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	stem = sanitizeToken(stem)
	if stem == "" {
		stem = "file"
	}
	maxStem := maxAttachmentNameLen - len(prefix) - 1 - len(ext)
	if maxStem < 1 {
		maxStem = 1
	}
	if len(stem) > maxStem {
		stem = strings.TrimRight(stem[:maxStem], ".-_")
		if stem == "" {
			stem = "file"
		}
	}
	name := prefix + "-" + stem + ext
	if !ValidAttachmentName(name) {
		return prefix + "-file"
	}
	return name
}

func cleanExt(ext string) string {
	ext = strings.ToLower(ext)
	if len(ext) < 2 || len(ext) > maxAttachmentExtLen || ext[0] != '.' {
		return ""
	}
	for i := 1; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return ""
		}
	}
	return ext
}

func sanitizeToken(s string) string {
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if ok {
			b.WriteByte(c)
			prevDash = false
			continue
		}
		if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), ".-_")
}

// StripMarkdownCode removes fenced code blocks (``` or ~~~) and inline backtick
// code spans from text so reference and URL extractors ignore code examples.
// Stripped regions are replaced with newlines or spaces so adjacent tokens do
// not merge. This is a lightweight linear scanner, not a full CommonMark parser.
func StripMarkdownCode(text string) string {
	if !strings.ContainsAny(text, "`~") {
		return text
	}
	return stripInlineCodeSpans(stripFencedCodeBlocks(text))
}

func stripFencedCodeBlocks(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	inFence := false
	var fenceChar byte
	var fenceLen int
	var fenceQuotes int

	pos := 0
	for pos < len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		var line, lineEnd string
		if nl < 0 {
			line = text[pos:]
			pos = len(text)
		} else {
			line = text[pos : pos+nl]
			lineEnd = "\n"
			pos += nl + 1
		}
		trimmedCR := strings.TrimSuffix(line, "\r")

		if inFence {
			body, ok := stripQuoteDepth(trimmedCR, fenceQuotes)
			if !ok {
				inFence = false
			} else {
				if isClosingFence(body, fenceChar, fenceLen) {
					inFence = false
				}
				b.WriteString(lineEnd)
				continue
			}
		}

		body, quotes := stripLeadingQuotes(trimmedCR)
		if ch, n, ok := parseOpeningFence(body); ok {
			inFence = true
			fenceChar = ch
			fenceLen = n
			fenceQuotes = quotes
			b.WriteString(lineEnd)
			continue
		}

		b.WriteString(line)
		b.WriteString(lineEnd)
	}
	return b.String()
}

func skipUpToSpaces(s string, maxSpaces int) string {
	n := 0
	for n < len(s) && n < maxSpaces && s[n] == ' ' {
		n++
	}
	return s[n:]
}

func stripLeadingQuotes(s string) (string, int) {
	depth := 0
	for {
		t := skipUpToSpaces(s, 3)
		if len(t) == 0 || t[0] != '>' {
			return s, depth
		}
		depth++
		s = t[1:]
		if len(s) > 0 && s[0] == ' ' {
			s = s[1:]
		}
	}
}

func stripQuoteDepth(s string, want int) (string, bool) {
	for range want {
		t := skipUpToSpaces(s, 3)
		if len(t) == 0 || t[0] != '>' {
			return "", false
		}
		s = t[1:]
		if len(s) > 0 && s[0] == ' ' {
			s = s[1:]
		}
	}
	return s, true
}

func parseOpeningFence(s string) (byte, int, bool) {
	t := skipUpToSpaces(s, 3)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return 0, 0, false
	}
	ch := t[0]
	n := 0
	for n < len(t) && t[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(t[n:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(s string, ch byte, minLen int) bool {
	t := skipUpToSpaces(s, 3)
	n := 0
	for n < len(t) && t[n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.Trim(t[n:], " \t") == ""
}

type backtickRun struct {
	start int
	end   int
}

func stripInlineCodeSpans(text string) string {
	if strings.IndexByte(text, '`') < 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))

	for paraStart := 0; paraStart < len(text); {
		paraEnd := nextParagraphEnd(text, paraStart)
		stripInlineParagraph(&b, text[paraStart:paraEnd])
		paraStart = paraEnd
	}
	return b.String()
}

func stripInlineParagraph(b *strings.Builder, para string) {
	if strings.IndexByte(para, '`') < 0 {
		b.WriteString(para)
		return
	}
	runsByLen := map[int][]backtickRun{}
	for i := 0; i < len(para); {
		if para[i] != '`' {
			i++
			continue
		}
		end := i
		for end < len(para) && para[end] == '`' {
			end++
		}
		n := end - i
		runsByLen[n] = append(runsByLen[n], backtickRun{start: i, end: end})
		i = end
	}

	nextIdx := make(map[int]int, len(runsByLen))
	for i := 0; i < len(para); {
		if para[i] != '`' {
			b.WriteByte(para[i])
			i++
			continue
		}
		if isOddBackslashes(para, i) {
			b.WriteByte('`')
			i++
			continue
		}
		runEnd := i
		for runEnd < len(para) && para[runEnd] == '`' {
			runEnd++
		}
		n := runEnd - i
		runs := runsByLen[n]
		idx := nextIdx[n]
		for idx < len(runs) && runs[idx].start < runEnd {
			idx++
		}
		nextIdx[n] = idx
		if idx < len(runs) {
			closer := runs[idx]
			nextIdx[n] = idx + 1
			if strings.IndexByte(para[runEnd:closer.start], '\n') >= 0 {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
			i = closer.end
			continue
		}
		b.WriteString(para[i:runEnd])
		i = runEnd
	}
}

func isOddBackslashes(s string, pos int) bool {
	n := 0
	for i := pos - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

func nextParagraphEnd(text string, start int) int {
	pos := start
	for pos < len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		if nl < 0 {
			return len(text)
		}
		lineEnd := pos + nl + 1
		if pos > start && isBlankLine(text[pos:pos+nl]) {
			return pos
		}
		pos = lineEnd
	}
	return len(text)
}

func isBlankLine(line string) bool {
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && line[i] != '\t' && line[i] != '\r' {
			return false
		}
	}
	return true
}

var commonHTMLTagNames = map[string]bool{
	"a": true, "b": true, "br": true, "code": true, "div": true,
	"em": true, "hr": true, "i": true, "img": true, "li": true,
	"ol": true, "p": true, "pre": true, "span": true, "strong": true,
	"sub": true, "sup": true, "table": true, "td": true, "th": true,
	"tr": true, "ul": true,
}

// IsPlaceholderURL reports whether raw looks like a documentation placeholder or
// template URL (such as trailing /... or /… ellipsis segments, or <...> / {...}
// template placeholders) rather than a concrete URL.
func IsPlaceholderURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	trimmed := trimNonDotTrailing(s)
	if hasTemplatePlaceholder(trimmed) {
		return true
	}
	pathPart := trimmed
	if i := strings.IndexByte(pathPart, '#'); i >= 0 {
		pathPart = pathPart[:i]
	}
	if i := strings.IndexByte(pathPart, '?'); i >= 0 {
		pathPart = pathPart[:i]
	}
	return hasEllipsisPlaceholder(pathPart)
}

func trimNonDotTrailing(s string) string {
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		s = s[1 : len(s)-1]
	}
	for len(s) > 0 {
		last := s[len(s)-1]
		if strings.ContainsRune(",;:!?]\"'", rune(last)) {
			s = s[:len(s)-1]
			continue
		}
		if last == ')' && strings.Count(s, ")") > strings.Count(s, "(") {
			s = s[:len(s)-1]
			continue
		}
		if last == '>' && strings.Count(s, ">") > strings.Count(s, "<") {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

func hasEllipsisPlaceholder(pathPart string) bool {
	return strings.HasSuffix(pathPart, "...") ||
		strings.HasSuffix(pathPart, "…") ||
		strings.Contains(pathPart, "/.../") ||
		strings.Contains(pathPart, "/…/")
}

func hasTemplatePlaceholder(s string) bool {
	return hasDelimitedPlaceholder(s, '<', '>') || hasDelimitedPlaceholder(s, '{', '}')
}

func hasDelimitedPlaceholder(s string, openCh, closeCh byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != openCh {
			continue
		}
		end := strings.IndexByte(s[i+1:], closeCh)
		if end <= 0 {
			continue
		}
		inner := s[i+1 : i+1+end]
		if !strings.ContainsAny(inner, " \t\r\n") && strings.IndexByte(inner, openCh) < 0 {
			return true
		}
	}
	return false
}

func hasAdjacentAnglePlaceholder(raw, rest string) bool {
	if len(rest) < 3 || rest[0] != '<' {
		return false
	}
	if rest[1] == '/' || rest[1] == '!' || rest[1] == '?' {
		return false
	}
	closeIdx := strings.IndexByte(rest[1:], '>')
	if closeIdx <= 0 {
		return false
	}
	inner := rest[1 : 1+closeIdx]
	if strings.ContainsAny(inner, " \t\r\n<\"'") || strings.Contains(inner, "://") {
		return false
	}
	after := rest[closeIdx+2:]
	if len(after) > 0 && (after[0] == '/' || after[0] == '?' || after[0] == '&' || after[0] == '=') {
		return true
	}
	last := raw[len(raw)-1]
	if last != '/' && last != '=' && last != '-' && last != '_' && last != '#' && last != ':' {
		return false
	}
	tagName := strings.TrimSuffix(inner, "/")
	return !commonHTMLTagNames[strings.ToLower(tagName)]
}

// ExtractURLs extracts deduplicated https:// URLs from text, ignoring Markdown
// fenced code blocks, inline backtick spans, and placeholder/template URLs, and
// stripping trailing punctuation.
func ExtractURLs(text string) []string {
	stripped := StripMarkdownCode(text)
	spans := rawURLPattern.FindAllStringIndex(stripped, -1)
	if len(spans) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, span := range spans {
		raw := stripped[span[0]:span[1]]
		if hasAdjacentAnglePlaceholder(raw, stripped[span[1]:]) || IsPlaceholderURL(raw) {
			continue
		}
		cleaned := trimURL(raw)
		if cleaned == "" || seen[cleaned] || IsPlaceholderURL(cleaned) {
			continue
		}
		u, err := url.Parse(cleaned)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
			continue
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out
}

func trimURL(raw string) string {
	s := raw
	for len(s) > 0 {
		last := s[len(s)-1]
		if strings.ContainsRune(".,;:!?]>\"'", rune(last)) {
			s = s[:len(s)-1]
			continue
		}
		if last == ')' && strings.Count(s, ")") > strings.Count(s, "(") {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

// PromptOptions configures how FormatPromptOpts renders hydrated context.
type PromptOptions struct {
	// ManifestOnly renders a 1-line index plus staged file path per item when
	// stagedDir is non-empty, falling back to bounded inline previews when
	// stagedDir is empty.
	ManifestOnly bool
}

// FormatPrompt formats b as plain untrusted text suitable for wrapping in a random fence.
func FormatPrompt(b Bundle, stagedDir string) string {
	return FormatPromptOpts(b, stagedDir, PromptOptions{})
}

// FormatPromptOpts formats b as plain untrusted text suitable for wrapping in a random fence,
// omitting overflow item markdown files from the Attachments block to avoid double-listing.
func FormatPromptOpts(b Bundle, stagedDir string, opts PromptOptions) string {
	if b.Empty() {
		return ""
	}
	var sb strings.Builder
	if len(b.Items) > 0 {
		sb.WriteString("Hydrated ticket context:\n")
		for _, it := range b.Items {
			title := singleLine(scrubUserinfo(it.Title))
			if title == "" {
				title = it.Kind
			}
			fmt.Fprintf(&sb, "- [%s] %s", it.Kind, title)
			if it.Author != "" {
				fmt.Fprintf(&sb, " (by %s)", singleLine(it.Author))
			}
			if !it.Created.IsZero() {
				fmt.Fprintf(&sb, " at %s", it.Created.UTC().Format(time.RFC3339))
			}
			if it.URL != "" {
				fmt.Fprintf(&sb, " — %s", scrubUserinfo(it.URL))
			}
			if it.Ref != "" {
				if it.URL != "" {
					fmt.Fprintf(&sb, " (%s)", singleLine(scrubUserinfo(it.Ref)))
				} else {
					fmt.Fprintf(&sb, " — %s", singleLine(scrubUserinfo(it.Ref)))
				}
			}
			if opts.ManifestOnly {
				if stagedDir != "" && it.StagedFile != "" {
					fmt.Fprintf(&sb, " — staged read-only at %s (inspect with read_file)\n", filepath.Join(stagedDir, it.StagedFile))
					continue
				}
				sb.WriteByte('\n')
				if it.Body != "" {
					preview := scrubUserinfo(it.Body)
					if len(preview) > inlineBodyClipBytes {
						preview = clipUTF8(preview, inlineBodyClipBytes) + "…"
					}
					for _, line := range strings.Split(strings.TrimRight(preview, "\n"), "\n") {
						fmt.Fprintf(&sb, "  %s\n", line)
					}
				}
				continue
			}
			sb.WriteByte('\n')
			if it.Body != "" {
				for _, line := range strings.Split(strings.TrimRight(scrubUserinfo(it.Body), "\n"), "\n") {
					fmt.Fprintf(&sb, "  %s\n", line)
				}
			}
			if it.StagedFile != "" && (it.Truncated || it.Body == "" || strings.HasSuffix(it.Body, "…")) {
				if stagedDir != "" {
					fmt.Fprintf(&sb, "  Full text staged read-only at %s (inspect with read_file).\n", filepath.Join(stagedDir, it.StagedFile))
				} else {
					fmt.Fprintf(&sb, "  Full text staged as %s.\n", it.StagedFile)
				}
			}
		}
	}
	var visibleAtts []Attachment
	for _, att := range b.Attachments {
		if strings.HasPrefix(att.SourceID, "overflow:") {
			continue
		}
		visibleAtts = append(visibleAtts, att)
	}
	if len(visibleAtts) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("Attachments:\n")
		for _, att := range visibleAtts {
			if att.Kind == "skipped" {
				fmt.Fprintf(&sb, "- %s (%s, %d bytes) [skipped: %s]\n", singleLine(att.OrigName), att.MIME, att.Size, singleLine(scrubUserinfo(att.SkippedReason)))
				continue
			}
			loc := att.Name
			if stagedDir != "" {
				loc = filepath.Join(stagedDir, att.Name)
			}
			label := singleLine(att.OrigName)
			if label == "" {
				label = att.Name
			}
			if att.MIME != "" {
				fmt.Fprintf(&sb, "- %s (%s, %s, %d bytes) at %s", label, att.Kind, att.MIME, att.Size, loc)
			} else {
				fmt.Fprintf(&sb, "- %s (%s, %d bytes) at %s", label, att.Kind, att.Size, loc)
			}
			if att.Fenced {
				sb.WriteString(" (fenced as untrusted data)")
			}
			if att.Summary != "" {
				fmt.Fprintf(&sb, " — %s", singleLine(scrubUserinfo(att.Summary)))
			}
			sb.WriteByte('\n')
		}
	}
	if len(b.UnresolvedLinks) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("External links referenced:\n")
		for _, ln := range b.UnresolvedLinks {
			status := "not fetched"
			if ln.Hydrated {
				status = "hydrated"
			}
			cleanURL := scrubUserinfo(ln.URL)
			cleanTitle := singleLine(scrubUserinfo(ln.Title))
			if cleanTitle != "" {
				fmt.Fprintf(&sb, "- %s — %s (%s)\n", cleanTitle, cleanURL, status)
			} else {
				fmt.Fprintf(&sb, "- %s (%s)\n", cleanURL, status)
			}
		}
	}
	if len(b.Warnings) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString("Hydration notices:\n")
		for _, w := range b.Warnings {
			fmt.Fprintf(&sb, "- %s\n", singleLine(scrubUserinfo(w)))
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func singleLine(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(cleaned), " ")
}

// StripURLQuery removes any query string and fragment from a URL so short-lived
// signed parameters such as ?jwt=... are never stored, cached, or logged.
func StripURLQuery(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if i := strings.IndexAny(trimmed, "?#"); i >= 0 {
		trimmed = trimmed[:i]
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
