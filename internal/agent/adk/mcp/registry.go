// Package mcp implements the standalone ADK Layer 2b MCP registry, transport
// builder, catalog discoverer, and hydration turn runner backed by
// google.golang.org/adk/v2/tool/mcptoolset and
// github.com/modelcontextprotocol/go-sdk/mcp. It is kept separate from
// internal/agent/adk so cmd/adk-worker never links MCP client code.
package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

const (
	// DefaultConfigFilename is the default ADK MCP registry file inside the
	// orchestrator state directory (mode 0400 or 0600).
	DefaultConfigFilename = "adk-mcp.json"

	maxConfigBytes     = 2 << 20
	maxSecretFileBytes = 1 << 20
	withheldText       = "[credential withheld]"
)

// DefaultConfigPath returns the default adk-mcp.json path inside ownDir.
func DefaultConfigPath(ownDir string) string {
	dir := strings.TrimSpace(ownDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, DefaultConfigFilename)
}

// Registry is the standalone ADK MCP server registry loaded from adk-mcp.json.
type Registry struct {
	Servers map[string]ServerConfig `json:"servers"`
}

// ServerConfig configures one stdio or Streamable HTTP MCP server for ADK
// Layer 2b hydration. Secret values belong in private 0400/0600 env_files or
// header_files, never inline in adk-mcp.json.
type ServerConfig struct {
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	EnvFiles    map[string]string `json:"env_files,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	HeaderFiles map[string]string `json:"header_files,omitempty"`
	Disabled    bool              `json:"disabled,omitempty"`
}

// TransportKind returns "stdio" for command-based servers, "http" for
// Streamable HTTP servers, or "" when neither is configured.
func (s ServerConfig) TransportKind() string {
	switch {
	case strings.TrimSpace(s.Command) != "":
		return "stdio"
	case strings.TrimSpace(s.URL) != "":
		return "http"
	default:
		return ""
	}
}

// LoadRegistry loads and strictly validates adk-mcp.json at path. A missing
// file returns (Registry{}, false, nil). Malformed JSON, weak permissions,
// inline secrets, invalid URLs, or bad secret-file permissions fail closed.
func LoadRegistry(path string) (Registry, bool, error) {
	expanded := expandHome(strings.TrimSpace(path))
	if expanded == "" {
		return Registry{}, false, errors.New("adk mcp config path is empty")
	}
	raw, exists, err := readPrivateFile(expanded, maxConfigBytes)
	if err != nil {
		return Registry{}, false, err
	}
	if !exists {
		return Registry{}, false, nil
	}
	reg, err := decodeRegistry(raw)
	if err != nil {
		return Registry{}, true, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := validateRegistry(reg); err != nil {
		return Registry{}, true, fmt.Errorf("validate %s: %w", path, err)
	}
	return reg, true, nil
}

// SecretFiles returns the expanded path of configPath plus every env_files and
// header_files path declared inside it so callers can deny all of them to
// sandboxed checks. Missing or unreadable config files return only configPath.
func SecretFiles(configPath string) []string {
	expanded := expandHome(strings.TrimSpace(configPath))
	if expanded == "" {
		return nil
	}
	seen := map[string]bool{expanded: true}
	out := []string{expanded}
	raw, exists, err := readRegularLimited(expanded, maxConfigBytes)
	if err != nil || !exists {
		return out
	}
	var reg Registry
	if err := json.Unmarshal(raw, &reg); err != nil {
		return out
	}
	for _, srv := range reg.Servers {
		for _, p := range srv.EnvFiles {
			ep := expandHome(strings.TrimSpace(p))
			if ep != "" && !seen[ep] {
				seen[ep] = true
				out = append(out, ep)
			}
		}
		for _, p := range srv.HeaderFiles {
			ep := expandHome(strings.TrimSpace(p))
			if ep != "" && !seen[ep] {
				seen[ep] = true
				out = append(out, ep)
			}
		}
	}
	slices.Sort(out)
	return out
}

// DoctorChecks performs static validation of the ADK MCP registry and every
// referenced private env_files / header_files secret without opening live MCP
// connections.
func DoctorChecks(configPath string) []agentrt.CheckResult {
	const name = "adk mcp config"
	path := strings.TrimSpace(configPath)
	if path == "" {
		return []agentrt.CheckResult{{
			Name:   name,
			Status: agentrt.CheckFail,
			Detail: "adk mcp config path is empty",
			Fix:    "configure runtime.adk.mcp_config_file or provide a valid state directory",
		}}
	}
	reg, exists, err := LoadRegistry(path)
	if err != nil {
		return []agentrt.CheckResult{{
			Name:   name,
			Status: agentrt.CheckFail,
			Detail: scrubError(err),
			Fix:    fmt.Sprintf("fix %s and ensure it and all env_files/header_files are mode 0400 or 0600", path),
		}}
	}
	if !exists {
		return []agentrt.CheckResult{{
			Name:   name,
			Status: agentrt.CheckOK,
			Detail: fmt.Sprintf("not configured (%s absent; optional)", path),
		}}
	}
	var enabledStdio, enabledHTTP, disabled int
	for _, srv := range reg.Servers {
		if srv.Disabled {
			disabled++
			continue
		}
		switch srv.TransportKind() {
		case "stdio":
			enabledStdio++
		case "http":
			enabledHTTP++
		}
	}
	enabled := enabledStdio + enabledHTTP
	return []agentrt.CheckResult{{
		Name:   name,
		Status: agentrt.CheckOK,
		Detail: fmt.Sprintf("%d enabled server(s) (%d stdio, %d http), %d disabled", enabled, enabledStdio, enabledHTTP, disabled),
	}}
}

func decodeRegistry(raw []byte) (Registry, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var reg *Registry
	if err := dec.Decode(&reg); err != nil {
		return Registry{}, errors.New(scrubError(err))
	}
	if reg == nil {
		return Registry{}, errors.New("registry JSON must be an object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Registry{}, errors.New("unexpected trailing JSON content")
	}
	return *reg, nil
}

func validateRegistry(reg Registry) error {
	names := make([]string, 0, len(reg.Servers))
	for name := range reg.Servers {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !ctxbundle.ValidMCPServer(name) {
			return fmt.Errorf("server %q has invalid name", scrubLabel(name, 64))
		}
		if len(secretscan.Found(name)) > 0 {
			return errors.New("server name matches a credential pattern")
		}
		if err := validateServerConfig(name, reg.Servers[name]); err != nil {
			return fmt.Errorf("server %q: %w", name, err)
		}
	}
	return nil
}

func validateServerConfig(name string, s ServerConfig) error {
	cmd := strings.TrimSpace(s.Command)
	rawURL := strings.TrimSpace(s.URL)
	if (cmd == "" && rawURL == "") || (cmd != "" && rawURL != "") {
		return errors.New("must set exactly one of command or url")
	}
	if cmd != "" {
		if len(s.Headers) > 0 || len(s.HeaderFiles) > 0 {
			return errors.New("stdio server must not set headers or header_files")
		}
		if strings.IndexByte(cmd, 0) >= 0 {
			return errors.New("command must not contain NUL bytes")
		}
		if isShellCommand(cmd) {
			return errors.New("stdio command must be a direct MCP executable, not a shell or env wrapper")
		}
		if len(secretscan.Found(cmd)) > 0 {
			return errors.New("command matches a credential pattern; use env_files instead")
		}
		for i, a := range s.Args {
			if strings.IndexByte(a, 0) >= 0 {
				return fmt.Errorf("args[%d] must not contain NUL bytes", i)
			}
			if len(secretscan.Found(a)) > 0 {
				return fmt.Errorf("args[%d] matches a credential pattern; use env_files instead", i)
			}
		}
		if err := validateEnvMaps(s.Env, s.EnvFiles, !s.Disabled); err != nil {
			return err
		}
		return nil
	}
	if len(s.Args) > 0 || len(s.Env) > 0 || len(s.EnvFiles) > 0 {
		return errors.New("http server must not set args, env, or env_files")
	}
	if err := validateHTTPURL(rawURL); err != nil {
		return err
	}
	if err := validateHeaderMaps(s.Headers, s.HeaderFiles, !s.Disabled); err != nil {
		return err
	}
	return nil
}

func isShellCommand(cmd string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(cmd)))
	switch base {
	case "sh", "bash", "zsh", "dash", "ash", "ksh", "csh", "tcsh", "fish", "env":
		return true
	default:
		return false
	}
}

func validateEnvMaps(env, envFiles map[string]string, checkFiles bool) error {
	keys := sortedKeys(env)
	for _, k := range keys {
		if len(secretscan.Found(k)) > 0 {
			return errors.New("env key matches a credential pattern")
		}
		if !validEnvKey(k) {
			return fmt.Errorf("invalid env key %q", scrubLabel(k, 40))
		}
		if strings.IndexByte(env[k], 0) >= 0 {
			return fmt.Errorf("env[%q] must not contain NUL bytes", k)
		}
		if len(secretscan.Found(env[k])) > 0 {
			return fmt.Errorf("env[%q] matches a credential pattern; move it to env_files", k)
		}
	}
	fileKeys := sortedKeys(envFiles)
	for _, k := range fileKeys {
		if len(secretscan.Found(k)) > 0 {
			return errors.New("env_files key matches a credential pattern")
		}
		if !validEnvKey(k) {
			return fmt.Errorf("invalid env_files key %q", scrubLabel(k, 40))
		}
		if _, dup := env[k]; dup {
			return fmt.Errorf("env key %q set in both env and env_files", k)
		}
		p := strings.TrimSpace(envFiles[k])
		if p == "" {
			return fmt.Errorf("env_files[%q] path is empty", k)
		}
		if checkFiles {
			val, err := readPrivateSecretValue(p)
			if err != nil {
				return fmt.Errorf("env_files[%q]: %w", k, err)
			}
			if strings.IndexByte(val, 0) >= 0 {
				return fmt.Errorf("env_files[%q] must not contain NUL bytes", k)
			}
		}
	}
	return nil
}

func isReservedProtocolHeader(lower string) bool {
	switch lower {
	case "accept", "content-type", "content-length", "host", "mcp-session-id", "mcp-protocol-version", "transfer-encoding", "connection":
		return true
	default:
		return false
	}
}

func validateHeaderMaps(headers, headerFiles map[string]string, checkFiles bool) error {
	canonical := map[string]string{}
	for _, k := range sortedKeys(headers) {
		if len(secretscan.Found(k)) > 0 {
			return errors.New("header key matches a credential pattern")
		}
		if !validHeaderKey(k) {
			return fmt.Errorf("invalid header key %q", scrubLabel(k, 40))
		}
		lower := strings.ToLower(k)
		if isReservedProtocolHeader(lower) {
			return fmt.Errorf("header %q is managed by the MCP HTTP transport and cannot be overridden", k)
		}
		if prev, dup := canonical[lower]; dup {
			return fmt.Errorf("duplicate header %q (conflicts with %q)", k, prev)
		}
		v := headers[k]
		if !validHeaderValue(v) {
			return fmt.Errorf("headers[%q] contains invalid control characters", k)
		}
		if len(secretscan.Found(v)) > 0 {
			return fmt.Errorf("headers[%q] matches a credential pattern; move it to header_files", k)
		}
		canonical[lower] = k
	}
	for _, k := range sortedKeys(headerFiles) {
		if len(secretscan.Found(k)) > 0 {
			return errors.New("header_files key matches a credential pattern")
		}
		if !validHeaderKey(k) {
			return fmt.Errorf("invalid header_files key %q", scrubLabel(k, 40))
		}
		lower := strings.ToLower(k)
		if isReservedProtocolHeader(lower) {
			return fmt.Errorf("header_files %q is managed by the MCP HTTP transport and cannot be overridden", k)
		}
		if prev, dup := canonical[lower]; dup {
			return fmt.Errorf("duplicate header %q (conflicts with %q)", k, prev)
		}
		canonical[lower] = k
		p := strings.TrimSpace(headerFiles[k])
		if p == "" {
			return fmt.Errorf("header_files[%q] path is empty", k)
		}
		if checkFiles {
			val, err := readPrivateSecretValue(p)
			if err != nil {
				return fmt.Errorf("header_files[%q]: %w", k, err)
			}
			if !validHeaderValue(val) {
				return fmt.Errorf("header_files[%q] contains invalid control characters", k)
			}
		}
	}
	return nil
}

func validateHTTPURL(rawURL string) error {
	if ctxbundle.URLUserinfo(rawURL) {
		return errors.New("url must not embed credentials/userinfo; use header_files instead")
	}
	if len(secretscan.Found(rawURL)) > 0 {
		return errors.New("url matches a credential pattern; use header_files instead")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("invalid url syntax")
	}
	if u.User != nil {
		return errors.New("url must not embed credentials/userinfo; use header_files instead")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("url must include a host")
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(host) {
			return nil
		}
		return errors.New("http url is allowed only for loopback hosts (127.0.0.1, ::1, localhost); use https")
	default:
		return fmt.Errorf("url scheme %q must be https (or http for loopback)", u.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c == '=' || c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

// validHeaderKey enforces the RFC 7230 token grammar (tchar) used by net/http.
func validHeaderKey(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlphaNum {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

// validHeaderValue enforces the RFC 7230 field-value grammar used by net/http:
// printable ASCII, obs-text (0x80..0xff), spaces, and horizontal tabs only.
func validHeaderValue(v string) bool {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c < 0x20 && c != '\t') || c == 0x7f {
			return false
		}
	}
	return true
}

func readPrivateSecretValue(p string) (string, error) {
	expanded := expandHome(strings.TrimSpace(p))
	if expanded == "" {
		return "", errors.New("secret file path is empty")
	}
	raw, exists, err := readPrivateFile(expanded, maxSecretFileBytes)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", fmt.Errorf("%s: %w", p, os.ErrNotExist)
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "", fmt.Errorf("%s is empty", p)
	}
	return trimmed, nil
}

func readPrivateFile(path string, maxBytes int64) ([]byte, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, true, fmt.Errorf("stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, true, fmt.Errorf("%s must be a regular file", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return nil, true, fmt.Errorf("%s must be owned by the current user", path)
	}
	if info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return nil, true, fmt.Errorf("%s has mode %04o; must be readable only by its owner (such as 0400 or 0600)", path, info.Mode().Perm())
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, true, fmt.Errorf("read %s: %w", path, err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, true, fmt.Errorf("%s exceeds %d bytes", path, maxBytes)
	}
	return raw, true, nil
}

func readRegularLimited(path string, maxBytes int64) ([]byte, bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || int64(len(raw)) > maxBytes {
		return nil, true, err
	}
	return raw, true, nil
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, rest)
		}
	}
	return p
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func scrubError(err error) string {
	if err == nil {
		return ""
	}
	return scrubLabel(stripURLsInText(err.Error()), 240)
}

func stripURLsInText(s string) string {
	return urlTokenRE.ReplaceAllStringFunc(s, func(raw string) string {
		trimmed := strings.TrimRight(raw, ".,;:!?)]}\"'")
		suffix := raw[len(trimmed):]
		if ctxbundle.URLUserinfo(trimmed) {
			return "[url withheld]" + suffix
		}
		if stripped := ctxbundle.StripURLQuery(trimmed); stripped != "" {
			return stripped + suffix
		}
		return "[url withheld]" + suffix
	})
}

func scrubLabel(s string, limit int) string {
	if len(secretscan.Found(s)) > 0 {
		return withheldText
	}
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	joined := strings.Join(strings.Fields(cleaned), " ")
	runes := []rune(joined)
	if len(runes) > limit {
		return string(runes[:limit]) + "..."
	}
	return joined
}
