package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	stdioTerminateDuration = 5 * time.Second
	maxHTTPRedirects       = 10
	maxHTTPResponseBytes   = 16 << 20
)

func buildTransport(ctx context.Context, cfg ServerConfig) (mcp.Transport, error) {
	switch cfg.TransportKind() {
	case "stdio":
		return buildStdioTransport(ctx, cfg)
	case "http":
		return buildHTTPTransport(cfg)
	default:
		return nil, errors.New("mcp server must set command or url")
	}
}

func buildStdioTransport(ctx context.Context, cfg ServerConfig) (mcp.Transport, error) {
	extra := make(map[string]string, len(cfg.Env)+len(cfg.EnvFiles))
	for _, k := range sortedKeys(cfg.Env) {
		if strings.IndexByte(cfg.Env[k], 0) >= 0 {
			return nil, fmt.Errorf("env[%q] must not contain NUL bytes", k)
		}
		extra[k] = cfg.Env[k]
	}
	for _, k := range sortedKeys(cfg.EnvFiles) {
		val, err := readPrivateSecretValue(cfg.EnvFiles[k])
		if err != nil {
			return nil, fmt.Errorf("env_files[%q]: %w", k, err)
		}
		if strings.IndexByte(val, 0) >= 0 {
			return nil, fmt.Errorf("env_files[%q] must not contain NUL bytes", k)
		}
		extra[k] = val
	}
	cmd := exec.CommandContext(ctx, strings.TrimSpace(cfg.Command), cfg.Args...)
	proc.Group(cmd, stdioTerminateDuration)
	cmd.Env = mergeEnv(proc.CleanEnv(), extra)
	return &mcp.CommandTransport{
		Command:           cmd,
		TerminateDuration: stdioTerminateDuration,
	}, nil
}

func buildHTTPTransport(cfg ServerConfig) (mcp.Transport, error) {
	endpoint := strings.TrimSpace(cfg.URL)
	target, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("invalid url syntax")
	}
	headers := make(map[string]string, len(cfg.Headers)+len(cfg.HeaderFiles))
	for _, k := range sortedKeys(cfg.Headers) {
		headers[k] = cfg.Headers[k]
	}
	for _, k := range sortedKeys(cfg.HeaderFiles) {
		val, err := readPrivateSecretValue(cfg.HeaderFiles[k])
		if err != nil {
			return nil, fmt.Errorf("header_files[%q]: %w", k, err)
		}
		if !validHeaderValue(val) {
			return nil, fmt.Errorf("header_files[%q] contains invalid control characters", k)
		}
		headers[k] = val
	}
	hc := newScopedHTTPClient(target.Scheme, target.Host, headers, http.DefaultTransport, maxHTTPResponseBytes)
	return &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           hc,
		DisableStandaloneSSE: true,
	}, nil
}

// newScopedHTTPClient returns an HTTP client that attaches headers only to
// requests matching originScheme and originHost, refuses cross-origin redirects
// and HTTPS-to-HTTP downgrades, and bounds response body bytes before decoding.
func newScopedHTTPClient(originScheme, originHost string, headers map[string]string, base http.RoundTripper, maxRespBytes int64) *http.Client {
	if base == nil {
		base = http.DefaultTransport
	}
	if maxRespBytes <= 0 {
		maxRespBytes = maxHTTPResponseBytes
	}
	return &http.Client{
		Transport: &originHeaderTransport{
			base:         base,
			originScheme: strings.ToLower(originScheme),
			originHost:   originHost,
			headers:      headers,
			maxRespBytes: maxRespBytes,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxHTTPRedirects {
				return fmt.Errorf("stopped after %d redirects", maxHTTPRedirects)
			}
			if strings.EqualFold(originScheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("refusing HTTPS to non-HTTPS redirect")
			}
			if !sameOrigin(req.URL, originScheme, originHost) {
				return errors.New("refusing cross-origin MCP redirect")
			}
			return nil
		},
	}
}

type originHeaderTransport struct {
	base         http.RoundTripper
	originScheme string
	originHost   string
	headers      map[string]string
	maxRespBytes int64
}

func (t *originHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if sameOrigin(clone.URL, t.originScheme, t.originHost) {
		for k, v := range t.headers {
			clone.Header.Set(k, v)
		}
	} else {
		for k := range t.headers {
			clone.Header.Del(k)
		}
	}
	resp, err := t.base.RoundTrip(clone)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &boundedReadCloser{
		rc:    resp.Body,
		limit: t.maxRespBytes,
	}
	return resp, nil
}

type boundedReadCloser struct {
	rc    io.ReadCloser
	read  int64
	limit int64
}

func (b *boundedReadCloser) Read(p []byte) (int, error) {
	if b.read > b.limit {
		return 0, fmt.Errorf("MCP HTTP response exceeded %d bytes", b.limit)
	}
	rem := b.limit - b.read + 1
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := b.rc.Read(p)
	b.read += int64(n)
	if b.read > b.limit {
		return 0, fmt.Errorf("MCP HTTP response exceeded %d bytes", b.limit)
	}
	return n, err
}

func (b *boundedReadCloser) Close() error {
	return b.rc.Close()
}

func sameOrigin(u *url.URL, scheme, host string) bool {
	if u == nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, scheme) {
		return false
	}
	want := &url.URL{Scheme: scheme, Host: host}
	return strings.EqualFold(u.Hostname(), want.Hostname()) && effectivePort(u) == effectivePort(want)
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func mergeEnv(base []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, overridden := extra[k]; overridden {
				continue
			}
		}
		out = append(out, kv)
	}
	for _, k := range sortedKeys(extra) {
		out = append(out, k+"="+extra[k])
	}
	return out
}
