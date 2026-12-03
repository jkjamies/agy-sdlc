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
	"strings"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
)

const maxMCPCatalogBytes = 4 << 20

// MCPCatalogPath returns the canonical 0600 cache path for discovered MCP tools under ownDir.
func MCPCatalogPath(ownDir string) string {
	return filepath.Join(ownDir, "hydrator-mcp.json")
}

// MCPDiscoverer discovers available MCP servers and tools for the active
// hydrator runtime without storing commands, URLs, headers, env values, or
// credentials in the resulting catalog.
type MCPDiscoverer interface {
	Discover(ctx context.Context) (ctxbundle.MCPCatalog, error)
}

// SyncMCPCatalog serializes discovery through atomic catalog publication under
// lock so overlapping refreshes never let an older discovery overwrite a newer
// catalog.
func SyncMCPCatalog(ctx context.Context, cachePath string, discoverer MCPDiscoverer) (ctxbundle.MCPCatalog, error) {
	if err := ctx.Err(); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	if discoverer == nil {
		return ctxbundle.MCPCatalog{}, errors.New("mcp discoverer is nil")
	}
	cachePath = strings.TrimSpace(cachePath)
	if cachePath == "" {
		return ctxbundle.MCPCatalog{}, errors.New("mcp catalog path is empty")
	}
	release, err := lock.AcquireWait(ctx, filepath.Dir(cachePath), "hydrator-mcp")
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	defer release()
	cat, err := discoverer.Discover(ctx)
	if err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	if err := ctx.Err(); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	if err := SaveMCPCatalog(cachePath, cat); err != nil {
		return ctxbundle.MCPCatalog{}, err
	}
	return cat, nil
}

// ClassifyReadOnlyHint conservatively classifies an MCP tool as read-looking
// from its name and description; ambiguous or mutating tools return false.
func ClassifyReadOnlyHint(toolName, description string) bool {
	return ctxbundle.ClassifyReadOnlyHint(toolName, description)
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
