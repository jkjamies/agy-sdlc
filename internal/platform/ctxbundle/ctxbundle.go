// Package ctxbundle defines the serializable hydrated context contract shared across the orchestrator, planner, and worker.
package ctxbundle

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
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

// DiscussionInlineBytes bounds the inline preview kept for a Kind "discussion"
// item in prompts and bundles; the lossless text lives in StagedFile.
const DiscussionInlineBytes = 4096

// TriageInlineBytes bounds the inline preview kept for a Kind "triage" item
// in prompts and bundles; the lossless text lives in StagedFile.
const TriageInlineBytes = 4096

const (
	inlineBodyClipBytes    = 512
	inlineBodyTightBytes   = 120
	discussionTightBytes   = 1024
	triageTightBytes       = 1024
	attachmentSHAPrefixLen = 12
	maxAttachmentNameLen   = 128
	maxAttachmentExtLen    = 12
)

var (
	recordIDPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	attachmentNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	sha256Pattern         = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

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
		if IsDiscussionItem(cp.Items[i]) {
			if len(cp.Items[i].Body) > DiscussionInlineBytes {
				cp.Items[i].Body = clipUTF8(cp.Items[i].Body, DiscussionInlineBytes) + "…"
				cp.Items[i].Truncated = true
			}
			continue
		}
		if IsTriageItem(cp.Items[i]) {
			if len(cp.Items[i].Body) > TriageInlineBytes {
				cp.Items[i].Body = clipUTF8(cp.Items[i].Body, TriageInlineBytes) + "…"
				cp.Items[i].Truncated = true
			}
			continue
		}
		if len(cp.Items[i].Body) > inlineBodyClipBytes {
			cp.Items[i].Body = clipUTF8(cp.Items[i].Body, inlineBodyClipBytes) + "…"
			cp.Items[i].Truncated = true
		}
	}
	if encodedSize(cp) <= maxBytes {
		return cp
	}
	for i := range cp.Items {
		if IsDiscussionItem(cp.Items[i]) {
			if len(cp.Items[i].Body) > discussionTightBytes {
				cp.Items[i].Body = clipUTF8(cp.Items[i].Body, discussionTightBytes) + "…"
				cp.Items[i].Truncated = true
			}
			continue
		}
		if IsTriageItem(cp.Items[i]) {
			if len(cp.Items[i].Body) > triageTightBytes {
				cp.Items[i].Body = clipUTF8(cp.Items[i].Body, triageTightBytes) + "…"
				cp.Items[i].Truncated = true
			}
			continue
		}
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
		idx := nextEvictIndex(cp.Items)
		if IsDiscussionItem(cp.Items[idx]) {
			if dropNonDiscussionOverflow(&cp, maxBytes) {
				if encodedSize(cp) <= maxBytes {
					break
				}
			}
			for len(cp.UnresolvedLinks) > 0 && encodedSize(cp) > maxBytes {
				cp.UnresolvedLinks = cp.UnresolvedLinks[:len(cp.UnresolvedLinks)-1]
			}
			for len(cp.Warnings) > 0 && encodedSize(cp) > maxBytes {
				cp.Warnings = cp.Warnings[:len(cp.Warnings)-1]
			}
			if encodedSize(cp) <= maxBytes {
				break
			}
		}
		dropped := cp.Items[idx]
		cp.Items = append(cp.Items[:idx], cp.Items[idx+1:]...)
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
		discFiles := map[string]bool{}
		for _, it := range cp.Items {
			if IsDiscussionItem(it) && it.StagedFile != "" {
				discFiles[it.StagedFile] = true
			}
		}
		idx := -1
		for i := len(cp.Attachments) - 1; i >= 0; i-- {
			att := cp.Attachments[i]
			if strings.HasPrefix(att.SourceID, "overflow:") && !discFiles[att.Name] {
				idx = i
				break
			}
		}
		if idx < 0 {
			for i := range cp.Attachments {
				if strings.HasPrefix(cp.Attachments[i].SourceID, "overflow:") {
					idx = i
					break
				}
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

// IsDiscussionItem reports whether it holds an owner Q&A or replan discussion round.
func IsDiscussionItem(it Item) bool {
	return strings.EqualFold(strings.TrimSpace(it.Kind), "discussion")
}

// IsTriageItem reports whether it holds pre-planning codebase discovery notes
// staged by the triage stage.
func IsTriageItem(it Item) bool {
	return strings.EqualFold(strings.TrimSpace(it.Kind), "triage")
}

func isMCPItem(it Item) bool {
	src := strings.ToLower(strings.TrimSpace(it.Source))
	kind := strings.ToLower(strings.TrimSpace(it.Kind))
	return src == "mcp" || strings.HasPrefix(src, "mcp:") || kind == "mcp" || strings.HasPrefix(kind, "mcp:")
}

// nextEvictIndex picks the next item to drop when shrinking a bundle:
// oldest native comment first, then oldest other non-discussion/non-triage
// native item, then oldest triage item, then oldest MCP item, and oldest
// discussion round last so owner Q&A decisions survive noisy comment threads
// and large payloads.
func nextEvictIndex(items []Item) int {
	for i, it := range items {
		if !IsDiscussionItem(it) && !IsTriageItem(it) && !isMCPItem(it) && strings.EqualFold(it.Kind, "comment") {
			return i
		}
	}
	for i, it := range items {
		if !IsDiscussionItem(it) && !IsTriageItem(it) && !isMCPItem(it) {
			return i
		}
	}
	for i, it := range items {
		if IsTriageItem(it) {
			return i
		}
	}
	for i, it := range items {
		if !IsDiscussionItem(it) {
			return i
		}
	}
	return 0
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

func dropNonDiscussionOverflow(cp *Bundle, maxBytes int) bool {
	removedAny := false
	for encodedSize(*cp) > maxBytes {
		discFiles := map[string]bool{}
		for _, it := range cp.Items {
			if IsDiscussionItem(it) && it.StagedFile != "" {
				discFiles[it.StagedFile] = true
			}
		}
		idx := -1
		for i := len(cp.Attachments) - 1; i >= 0; i-- {
			att := cp.Attachments[i]
			if strings.HasPrefix(att.SourceID, "overflow:") && !discFiles[att.Name] {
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
		removedAny = true
	}
	return removedAny
}
