package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func writePrivate(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func startInMemoryMCPServer(t *testing.T, register func(srv *mcp.Server)) mcp.Transport {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "test-mcp", Version: "1.0.0"}, nil)
	register(srv)
	clientTr, serverTr := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	var (
		mu     sync.Mutex
		closed bool
		ss     *mcp.ServerSession
	)
	sessionDone := make(chan struct{})
	go func() {
		defer close(sessionDone)
		s, err := srv.Connect(ctx, serverTr, nil)
		if err != nil {
			return
		}
		mu.Lock()
		if closed {
			mu.Unlock()
			_ = s.Close()
			return
		}
		ss = s
		mu.Unlock()
		_ = s.Wait()
	}()
	t.Cleanup(func() {
		cancel()
		mu.Lock()
		closed = true
		s := ss
		mu.Unlock()
		if s != nil {
			_ = s.Close()
		}
		<-sessionDone
	})
	return clientTr
}

type fakeLLM struct {
	mu       sync.Mutex
	calls    int
	requests []*model.LLMRequest
	fn       func(ctx context.Context, call int, req *model.LLMRequest) (*model.LLMResponse, error)
}

func (f *fakeLLM) Name() string { return "fake-gemini" }

func (f *fakeLLM) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		f.mu.Lock()
		f.calls++
		call := f.calls
		f.requests = append(f.requests, req)
		f.mu.Unlock()
		resp, err := f.fn(ctx, call, req)
		yield(resp, err)
	}
}

func TestLoadRegistryValidationSecretFilesAndDoctorChecks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	envSec := writePrivate(t, dir, "token.env", "my-secret-token\n", 0o400)
	hdrSec := writePrivate(t, dir, "auth.hdr", "Bearer my-http-token\n", 0o600)
	badPerm := writePrivate(t, dir, "world.sec", "secret", 0o644)
	multilineHdr := writePrivate(t, dir, "multi.hdr", "line1\nline2", 0o600)
	nulEnv := writePrivate(t, dir, "nul.env", "a\x00b", 0o600)
	synTok := "gh" + "p_" + strings.Repeat("a", 36)

	if DefaultConfigPath("") != "" || DefaultConfigPath(dir) != filepath.Join(dir, DefaultConfigFilename) {
		t.Fatalf("DefaultConfigPath unexpected")
	}

	// Missing config is non-fatal for LoadRegistry and CheckOK for DoctorChecks.
	missingPath := filepath.Join(dir, "absent.json")
	if _, exists, err := LoadRegistry(missingPath); err != nil || exists {
		t.Fatalf("LoadRegistry(missing) = (%v, %v), want (false, nil)", exists, err)
	}
	if checks := DoctorChecks(missingPath); len(checks) != 1 || checks[0].Status != agentrt.CheckOK {
		t.Fatalf("DoctorChecks(missing) = %+v", checks)
	}
	if checks := DoctorChecks(""); len(checks) != 1 || checks[0].Status != agentrt.CheckFail {
		t.Fatalf("DoctorChecks(empty) = %+v", checks)
	}

	// Valid mixed registry with stdio, https, loopback http, and disabled server.
	validPath := writePrivate(t, dir, "valid.json", fmt.Sprintf(`{
  "servers": {
    "docs": {
      "command": "npx",
      "args": ["-y", "docs-mcp"],
      "env": {"LOG_LEVEL": "info"},
      "env_files": {"API_TOKEN": %q}
    },
    "remote-kb": {
      "url": "https://kb.example.com/mcp",
      "headers": {"X-Client": "agy-sdlc"},
      "header_files": {"Authorization": %q}
    },
    "local-dev": {
      "url": "http://127.0.0.1:8080/mcp"
    },
    "paused": {
      "url": "https://paused.example.com/mcp",
      "header_files": {"Authorization": "/nonexistent/ignored-while-disabled"},
      "disabled": true
    }
  }
}`, envSec, hdrSec), 0o600)

	reg, exists, err := LoadRegistry(validPath)
	if err != nil || !exists || len(reg.Servers) != 4 {
		t.Fatalf("LoadRegistry(valid) = (%d, %v, %v)", len(reg.Servers), exists, err)
	}
	if reg.Servers["docs"].TransportKind() != "stdio" || reg.Servers["remote-kb"].TransportKind() != "http" || (ServerConfig{}).TransportKind() != "" {
		t.Fatalf("TransportKind mismatch")
	}

	// SecretFiles includes config + all env_files and header_files (even for disabled servers).
	secFiles := SecretFiles(validPath)
	for _, want := range []string{validPath, envSec, hdrSec, "/nonexistent/ignored-while-disabled"} {
		if !slices.Contains(secFiles, want) {
			t.Fatalf("SecretFiles = %v, missing %q", secFiles, want)
		}
	}

	checks := DoctorChecks(validPath)
	if len(checks) != 1 || checks[0].Status != agentrt.CheckOK || !strings.Contains(checks[0].Detail, "3 enabled server(s)") {
		t.Fatalf("DoctorChecks(valid) = %+v", checks)
	}

	// Reject weak permissions on registry file itself.
	weakCfg := writePrivate(t, dir, "weak.json", `{"servers":{}}`, 0o644)
	if _, _, err := LoadRegistry(weakCfg); err == nil {
		t.Fatal("LoadRegistry(0644) = nil, want error")
	}
	if c := DoctorChecks(weakCfg); len(c) != 1 || c[0].Status != agentrt.CheckFail {
		t.Fatalf("DoctorChecks(weak) = %+v", c)
	}

	// Reject FIFO as secret/config file.
	fifo := filepath.Join(dir, "adk-mcp.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadRegistry(fifo); err == nil {
		t.Fatal("LoadRegistry(fifo) = nil, want error")
	}

	// Reject malformed configs, inline secrets, bad URLs, overlaps, bad secret files.
	badCases := []struct {
		name string
		body string
	}{
		{"unknown_field", `{"servers":{},"bogus":1}`},
		{"cred_unknown_field", fmt.Sprintf(`{"servers":{},%q:1}`, synTok)},
		{"null_registry", `null`},
		{"trailing_json", `{"servers":{}} {}`},
		{"bad_server_name", `{"servers":{"bad..name":{"command":"x"}}}`},
		{"cred_server_name", fmt.Sprintf(`{"servers":{%q:{"command":"x"}}}`, synTok)},
		{"neither_cmd_nor_url", `{"servers":{"s":{}}}`},
		{"both_cmd_and_url", `{"servers":{"s":{"command":"x","url":"https://a.example.com"}}}`},
		{"stdio_with_headers", `{"servers":{"s":{"command":"x","headers":{"A":"b"}}}}`},
		{"stdio_shell_cmd", `{"servers":{"s":{"command":"/bin/bash","args":["-c","echo"]}}}`},
		{"stdio_env_wrapper", `{"servers":{"s":{"command":"/usr/bin/env","args":["npx"]}}}`},
		{"stdio_nul_env", `{"servers":{"s":{"command":"x","env":{"FOO":"a\u0000b"}}}}`},
		{"stdio_nul_env_file", fmt.Sprintf(`{"servers":{"s":{"command":"x","env_files":{"FOO":%q}}}}`, nulEnv)},
		{"cred_env_key", fmt.Sprintf(`{"servers":{"s":{"command":"x","env":{%q:"ok"}}}}`, synTok)},
		{"cred_header_key", fmt.Sprintf(`{"servers":{"s":{"url":"https://example.com/mcp","headers":{%q:"ok"}}}}`, synTok)},
		{"bad_url_parse", `{"servers":{"s":{"url":"https://example.com/%zz?sig=secret-parse-query"}}}`},
		{"http_with_args", `{"servers":{"s":{"url":"https://a.example.com","args":["x"]}}}`},
		{"inline_secret_arg", fmt.Sprintf(`{"servers":{"s":{"command":"x","args":[%q]}}}`, synTok)},
		{"inline_secret_env", fmt.Sprintf(`{"servers":{"s":{"command":"x","env":{"TOK":%q}}}}`, synTok)},
		{"env_overlap", fmt.Sprintf(`{"servers":{"s":{"command":"x","env":{"A":"1"},"env_files":{"A":%q}}}}`, envSec)},
		{"bad_env_file_perm", fmt.Sprintf(`{"servers":{"s":{"command":"x","env_files":{"A":%q}}}}`, badPerm)},
		{"plain_http_remote", `{"servers":{"s":{"url":"http://example.com/mcp"}}}`},
		{"url_userinfo", `{"servers":{"s":{"url":"https://user:pass@example.com/mcp"}}}`},
		{"url_ftp", `{"servers":{"s":{"url":"ftp://example.com/mcp"}}}`},
		{"inline_secret_header", fmt.Sprintf(`{"servers":{"s":{"url":"https://example.com/mcp","headers":{"Authorization":%q}}}}`, synTok)},
		{"header_overlap", fmt.Sprintf(`{"servers":{"s":{"url":"https://example.com/mcp","headers":{"X-Tok":"1"},"header_files":{"x-tok":%q}}}}`, hdrSec)},
		{"header_dup_inline", `{"servers":{"s":{"url":"https://example.com/mcp","headers":{"X-Mode":"1","x-mode":"2"}}}}`},
		{"header_dup_files", fmt.Sprintf(`{"servers":{"s":{"url":"https://example.com/mcp","header_files":{"X-Tok":%q,"x-tok":%q}}}}`, hdrSec, hdrSec)},
		{"header_invalid_token", `{"servers":{"s":{"url":"https://example.com/mcp","headers":{"X/Test":"1"}}}}`},
		{"header_reserved_accept", `{"servers":{"s":{"url":"https://example.com/mcp","headers":{"Accept":"application/json"}}}}`},
		{"header_reserved_session_file", fmt.Sprintf(`{"servers":{"s":{"url":"https://example.com/mcp","header_files":{"Mcp-Session-Id":%q}}}}`, hdrSec)},
		{"header_nul_value", `{"servers":{"s":{"url":"https://example.com/mcp","headers":{"X-Test":"a\u0000b"}}}}`},
		{"multiline_header_file", fmt.Sprintf(`{"servers":{"s":{"url":"https://example.com/mcp","header_files":{"Authorization":%q}}}}`, multilineHdr)},
		{"bad_header_file_perm", fmt.Sprintf(`{"servers":{"s":{"url":"https://example.com/mcp","header_files":{"Authorization":%q}}}}`, badPerm)},
	}
	for _, tc := range badCases {
		p := writePrivate(t, dir, tc.name+".json", tc.body, 0o600)
		if _, _, err := LoadRegistry(p); err == nil {
			t.Errorf("LoadRegistry(%s) = nil, want error", tc.name)
		} else if strings.Contains(err.Error(), "secret-parse-query") || strings.Contains(err.Error(), synTok) {
			t.Errorf("fixture %s: LoadRegistry error retained sensitive input", tc.name)
		}
	}
}

func TestScopedHTTPClientRejectsCrossOriginRedirectBoundsBodyAndSetsProcGroup(t *testing.T) {
	t.Parallel()
	var (
		mu           sync.Mutex
		gotSameAuth  string
		gotRedirAuth string
		crossHit     bool
	)
	cross := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		crossHit = true
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer cross.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			mu.Lock()
			gotSameAuth = r.Header.Get("Authorization") + "|" + r.Header.Get("X-Secret")
			mu.Unlock()
			_, _ = w.Write([]byte("ok"))
		case "/same-redir":
			http.Redirect(w, r, "/same-target", http.StatusTemporaryRedirect)
		case "/same-target":
			mu.Lock()
			gotRedirAuth = r.Header.Get("Authorization") + "|" + r.Header.Get("X-Secret")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case "/huge":
			_, _ = w.Write([]byte(strings.Repeat("x", 128)))
		default:
			http.Redirect(w, r, cross.URL+"/target", http.StatusTemporaryRedirect)
		}
	}))
	defer origin.Close()

	originHost := strings.TrimPrefix(origin.URL, "http://")
	hc := newScopedHTTPClient("http", originHost, map[string]string{
		"Authorization": "Bearer topsecret",
		"X-Secret":      "val",
	}, http.DefaultTransport, 64)

	resp, err := hc.Get(origin.URL + "/same")
	if err != nil {
		t.Fatalf("same-origin GET = %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	mu.Lock()
	sameAuth := gotSameAuth
	mu.Unlock()
	if sameAuth != "Bearer topsecret|val" {
		t.Fatal("same-origin request did not attach expected configured headers")
	}

	// Same-origin redirect succeeds and keeps headers.
	respSame, err := hc.Get(origin.URL + "/same-redir")
	if err != nil {
		t.Fatalf("same-origin redirect GET = %v", err)
	}
	_ = respSame.Body.Close()
	mu.Lock()
	redirAuth := gotRedirAuth
	mu.Unlock()
	if redirAuth != "Bearer topsecret|val" {
		t.Fatal("same-origin redirect did not preserve expected configured headers")
	}

	// Cross-origin redirect is refused without contacting the second origin.
	if respCross, err := hc.Get(origin.URL + "/redir"); err == nil {
		_ = respCross.Body.Close()
		t.Fatal("cross-origin redirect succeeded, want error")
	}
	mu.Lock()
	hitCross := crossHit
	mu.Unlock()
	if hitCross {
		t.Fatal("cross-origin server was contacted on refused redirect")
	}

	// Oversized HTTP response returns a bounded read error before unbounded allocation.
	respHuge, err := hc.Get(origin.URL + "/huge")
	if err != nil {
		t.Fatalf("GET /huge = %v", err)
	}
	_, readErr := io.ReadAll(respHuge.Body)
	_ = respHuge.Body.Close()
	if readErr == nil || !strings.Contains(readErr.Error(), "exceeded") {
		t.Fatalf("ReadAll(/huge) err = %v, want exceeded limit error", readErr)
	}

	// Effective-port same-origin check treats implicit and explicit default ports identically.
	httpsHC := newScopedHTTPClient("https", "secure.example.com", map[string]string{"Authorization": "Bearer x"}, http.DefaultTransport, 0)
	samePortReq, _ := http.NewRequest(http.MethodGet, "https://secure.example.com:443/next", nil)
	if err := httpsHC.CheckRedirect(samePortReq, []*http.Request{samePortReq}); err != nil {
		t.Fatalf("CheckRedirect(https->https:443) = %v, want nil", err)
	}
	diffPortReq, _ := http.NewRequest(http.MethodGet, "https://secure.example.com:8443/next", nil)
	if err := httpsHC.CheckRedirect(diffPortReq, []*http.Request{diffPortReq}); err == nil {
		t.Fatal("CheckRedirect(https->https:8443) = nil, want error")
	}
	downgradeReq, _ := http.NewRequest(http.MethodGet, "http://secure.example.com/downgrade", nil)
	if err := httpsHC.CheckRedirect(downgradeReq, []*http.Request{downgradeReq}); err == nil {
		t.Fatal("CheckRedirect(https->http) = nil, want error")
	}

	// Stdio transport merges env cleanly and puts the command in its own process group.
	envFile := writePrivate(t, t.TempDir(), "s.env", "secret-val\n", 0o600)
	tr, err := buildTransport(context.Background(), ServerConfig{
		Command:  "true",
		Args:     []string{"--ok"},
		Env:      map[string]string{"FOO": "bar"},
		EnvFiles: map[string]string{"SECRET": envFile},
	})
	if err != nil {
		t.Fatalf("buildTransport(stdio) = %v", err)
	}
	ct, ok := tr.(*mcp.CommandTransport)
	if !ok || !slices.Contains(ct.Command.Env, "FOO=bar") || !slices.Contains(ct.Command.Env, "SECRET=secret-val") {
		t.Fatal("CommandTransport did not merge configured env and env_files values")
	}
	if ct.Command.SysProcAttr == nil || !ct.Command.SysProcAttr.Setpgid || ct.Command.Cancel == nil {
		t.Fatalf("CommandTransport missing proc.Group setup: SysProcAttr=%+v Cancel=%v", ct.Command.SysProcAttr, ct.Command.Cancel != nil)
	}

	// HTTP transport resolves headers + header_files into a StreamableClientTransport.
	hdrFile := writePrivate(t, t.TempDir(), "auth.hdr", "Bearer test-token\n", 0o600)
	httpTr, err := buildTransport(context.Background(), ServerConfig{
		URL:         origin.URL + "/same",
		Headers:     map[string]string{"X-Client": "agy-sdlc"},
		HeaderFiles: map[string]string{"Authorization": hdrFile},
	})
	if err != nil {
		t.Fatalf("buildTransport(http) = %v", err)
	}
	st, ok := httpTr.(*mcp.StreamableClientTransport)
	if !ok || !st.DisableStandaloneSSE || st.HTTPClient == nil {
		t.Fatalf("StreamableClientTransport = %+v", st)
	}
	if _, err := buildTransport(context.Background(), ServerConfig{}); err == nil {
		t.Fatal("buildTransport(empty) = nil, want error")
	}
}

func TestDiscovererCatalogsHealthyAndDisconnectedServersSafely(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synTok := "gh" + "p_" + strings.Repeat("b", 36)

	// Missing config -> empty catalog + warning.
	emptyCat, err := (Discoverer{
		ConfigPath: filepath.Join(dir, "missing.json"),
		Now:        func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) },
	}).Discover(context.Background())
	if err != nil || len(emptyCat.Servers) != 0 || len(emptyCat.Warnings) == 0 {
		t.Fatalf("Discover(missing) = (%+v, %v)", emptyCat, err)
	}

	// Healthy in-memory MCP server with read-only, mutating (even if server claims ReadOnlyHint!), secret-bearing description, and query URL.
	docsTransport := startInMemoryMCPServer(t, func(srv *mcp.Server) {
		readOnlyTrue := true
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "search_docs",
			Description: "Search https://docs.example.com/api?token=secret-jwt documentation",
		}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "delete_doc",
			Description: "Deletes a document permanently",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnlyTrue}, // untrusted; must be ignored
		}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "get_secret",
			Description: "Uses credential " + synTok,
		}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	})

	cfgPath := writePrivate(t, dir, "adk-mcp.json", `{
  "servers": {
    "broken": {"url": "https://broken.example.com/mcp"},
    "docs": {"command": "fake-docs"},
    "off": {"command": "fake-off", "disabled": true}
  }
}`, 0o600)

	cat, err := (Discoverer{
		ConfigPath: cfgPath,
		Timeout:    5 * time.Second,
		Now:        func() time.Time { return time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC) },
		TransportFor: func(name string, _ ServerConfig) (mcp.Transport, error) {
			if name == "docs" {
				return docsTransport, nil
			}
			return nil, errors.New("GET https://broken.example.com/mcp?sig=opaque-secret-query failed")
		},
	}).Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover = %v", err)
	}
	if len(cat.Servers) != 2 {
		t.Fatalf("fixture adk-mcp-discover: server count = %d, want 2 (broken + docs; off skipped)", len(cat.Servers))
	}
	rawCat, _ := json.Marshal(cat)
	if strings.Contains(string(rawCat), synTok) || strings.Contains(string(rawCat), "secret-jwt") || strings.Contains(string(rawCat), "opaque-secret-query") {
		t.Fatal("fixture adk-mcp-discover: serialized catalog retained synthetic secret or query parameter")
	}
	if line := formatBreadcrumb(time.Second, 1, synTok, "arg"); strings.Contains(line, synTok) || !strings.Contains(line, withheldText) {
		t.Fatal("fixture adk-mcp-breadcrumb: formatBreadcrumb retained credential-shaped tool name")
	}
	if tgt := toolTarget(map[string]any{"url": "https://docs.example.com/doc?sig=signed-url-secret"}); strings.Contains(tgt, "signed-url-secret") || !strings.Contains(tgt, "https://docs.example.com/doc") {
		t.Fatal("fixture adk-mcp-target: toolTarget retained URL query parameter")
	}
	if cat.Servers[0].Name != "broken" || cat.Servers[0].Status != ctxbundle.MCPStatusDisconnected || cat.Servers[0].Cached {
		t.Fatalf("broken server = %+v", cat.Servers[0])
	}
	docsSrv := cat.Servers[1]
	if docsSrv.Name != "docs" || docsSrv.Status != ctxbundle.MCPStatusConnected || !docsSrv.Cached || len(docsSrv.Tools) != 3 {
		t.Fatalf("docs server = %+v", docsSrv)
	}
	byTool := map[string]ctxbundle.MCPTool{}
	for _, tl := range docsSrv.Tools {
		byTool[tl.Name] = tl
	}
	if !byTool["search_docs"].ReadOnlyHint || !strings.Contains(byTool["search_docs"].Description, "https://docs.example.com/api") {
		t.Fatalf("search_docs = %+v", byTool["search_docs"])
	}
	if byTool["delete_doc"].ReadOnlyHint {
		t.Fatalf("delete_doc must ignore untrusted server ReadOnlyHint annotation: %+v", byTool["delete_doc"])
	}
	if byTool["get_secret"].ReadOnlyHint || !strings.Contains(byTool["get_secret"].Description, "[description withheld") {
		t.Fatalf("get_secret = %+v", byTool["get_secret"])
	}
}

func TestRunnerEndToEndAllowlistFilteringSubmitAndSessionCleanup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	synTok := "gh" + "p_" + strings.Repeat("z", 36)

	type searchInput struct {
		Query string `json:"query"`
	}
	var mcpCalled bool
	docsTransport := startInMemoryMCPServer(t, func(srv *mcp.Server) {
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "search_docs",
			Description: "Search documentation pages",
		}, func(_ context.Context, _ *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, any, error) {
			mcpCalled = true
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "Found architecture doc for " + in.Query}},
			}, nil, nil
		})
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "delete_docs",
			Description: "Delete documentation pages (must be filtered out)",
		}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			t.Error("non-allowlisted delete_docs tool was invoked!")
			return &mcp.CallToolResult{}, nil, nil
		})
	})

	cfgPath := writePrivate(t, dir, "adk-mcp.json", `{"servers":{"docs":{"command":"fake-docs"}}}`, 0o600)

	var declaredNames []string
	var sawToolResponse bool
	llm := &fakeLLM{
		fn: func(_ context.Context, call int, req *model.LLMRequest) (*model.LLMResponse, error) {
			if call == 1 {
				for _, tl := range req.Config.Tools {
					for _, fd := range tl.FunctionDeclarations {
						declaredNames = append(declaredNames, fd.Name)
					}
				}
				return &model.LLMResponse{
					Content: &genai.Content{
						Role: genai.RoleModel,
						Parts: []*genai.Part{{
							FunctionCall: &genai.FunctionCall{
								ID:   "fc-1",
								Name: "docs_search_docs",
								Args: map[string]any{"query": "mcp architecture " + synTok},
							},
						}},
					},
					UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
						PromptTokenCount:     100,
						CandidatesTokenCount: 20,
						ThoughtsTokenCount:   5,
					},
				}, nil
			}
			if call == 2 {
				for _, c := range req.Contents {
					for _, p := range c.Parts {
						if p.FunctionResponse != nil && p.FunctionResponse.Name == "docs_search_docs" {
							sawToolResponse = true
						}
					}
				}
				// First try invalid submit_hydration (unallowlisted tool attribution) to verify rejection before SkipSummarization.
				return &model.LLMResponse{
					Content: &genai.Content{
						Role: genai.RoleModel,
						Parts: []*genai.Part{{
							FunctionCall: &genai.FunctionCall{
								ID:   "fc-2",
								Name: submitHydrationToolName,
								Args: map[string]any{
									"items": []any{map[string]any{
										"tool":  "docs/other_tool",
										"kind":  "mcp",
										"title": "Arch",
										"body":  "Body",
									}},
									"link_warnings": []any{},
									"warnings":      []any{},
								},
							},
						}},
					},
					UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
						PromptTokenCount:     140,
						CandidatesTokenCount: 15,
					},
				}, nil
			}
			// Third call submits valid structured hydration output (SkipSummarization stops the loop).
			return &model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{{
						FunctionCall: &genai.FunctionCall{
							ID:   "fc-3",
							Name: submitHydrationToolName,
							Args: map[string]any{
								"items": []any{map[string]any{
									"url":   "https://docs.example.com/arch",
									"tool":  "docs/search_docs",
									"kind":  "mcp",
									"title": "MCP Architecture",
									"body":  "Found architecture doc.",
								}},
								"link_warnings": []any{},
								"warnings":      []any{},
							},
						},
					}},
				},
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
					PromptTokenCount:        180,
					CandidatesTokenCount:    30,
					CachedContentTokenCount: 50,
				},
			}, nil
		},
	}

	svc := session.InMemoryService()
	var stepsBuf bytes.Buffer
	var progress []agentrt.TurnProgress
	r := &Runner{
		ConfigPath: cfgPath,
		LLM:        llm,
		Sessions:   svc,
		NewID:      func() string { return "sess-hydrate-1" },
		TransportFor: func(name string, _ ServerConfig) (mcp.Transport, error) {
			if name != "docs" {
				return nil, fmt.Errorf("unexpected server %q", name)
			}
			return docsTransport, nil
		},
	}

	guidance := r.MCPGuidance()
	if !strings.Contains(guidance.ToolRules, "<server>_<tool>") || !strings.Contains(guidance.Submit, submitHydrationToolName) {
		t.Fatalf("MCPGuidance() = %+v", guidance)
	}

	run, err := r.RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{
		Prompt:       "Hydrate https://docs.example.com/arch",
		AllowedTools: []string{"docs/search_docs"},
		Steps:        &stepsBuf,
		OnProgress:   func(p agentrt.TurnProgress) { progress = append(progress, p) },
	})
	if err != nil {
		t.Fatalf("RunMCPTurn = %v", err)
	}
	if !mcpCalled || !sawToolResponse {
		t.Fatalf("mcpCalled=%v sawToolResponse=%v, want both true", mcpCalled, sawToolResponse)
	}
	slices.Sort(declaredNames)
	if !slices.Equal(declaredNames, []string{"docs_search_docs", submitHydrationToolName}) {
		t.Fatalf("declared tools = %v, want ONLY [docs_search_docs submit_hydration]", declaredNames)
	}
	if run.Runtime != "adk" || !run.UsageIsTurnDelta || run.Envelope.Status != "SUCCESS" || run.Envelope.NumTurns != 3 {
		t.Fatalf("run = %+v", run)
	}
	if run.Envelope.Usage == nil || run.Envelope.Usage.InputTokens != 420 || run.Envelope.Usage.OutputTokens != 70 || run.Envelope.Usage.ThinkingTokens != 5 || run.Envelope.Usage.CacheReadTokens != 50 {
		t.Fatalf("usage = %+v", run.Envelope.Usage)
	}
	var parsed submitHydrationArgs
	if err := json.Unmarshal(run.Envelope.StructuredOutput, &parsed); err != nil {
		t.Fatalf("unmarshal StructuredOutput = %v", err)
	}
	if len(parsed.Items) != 1 || parsed.Items[0].Tool != "docs/search_docs" || parsed.Items[0].Title != "MCP Architecture" {
		t.Fatalf("parsed = %+v", parsed)
	}
	if strings.Contains(stepsBuf.String(), synTok) || !strings.Contains(stepsBuf.String(), "docs_search_docs") {
		t.Fatal("fixture adk-mcp-steps: step log either retained synthetic token or omitted docs_search_docs")
	}
	if len(progress) != 3 {
		t.Fatalf("progress events = %d, want 3", len(progress))
	}
	// Session must be evicted after RunMCPTurn returns.
	if _, err := svc.Get(context.Background(), &session.GetRequest{AppName: appName, UserID: hydrateUserID, SessionID: "sess-hydrate-1"}); err == nil {
		t.Fatal("in-memory session was not evicted after RunMCPTurn")
	}
}

func TestRunnerErrorAndIncompletePaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := writePrivate(t, dir, "adk-mcp.json", `{
  "servers": {
    "a": {"command": "x"},
    "a_b": {"command": "y"},
    "off": {"command": "z", "disabled": true}
  }
}`, 0o600)

	// Input/config validation errors.
	rBase := &Runner{ConfigPath: cfgPath, LLM: &fakeLLM{}}
	for _, allowed := range [][]string{
		nil,
		{"no-slash"},
		{"unknown/tool"},
		{"off/tool"},
		{"a/b_c", "a_b/c"}, // exposed name collision a_b_c
	} {
		if _, err := rBase.RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{AllowedTools: allowed}); err == nil {
			t.Errorf("RunMCPTurn(%v) = nil, want error", allowed)
		}
	}

	makeTransport := func(string, ServerConfig) (mcp.Transport, error) {
		return startInMemoryMCPServer(t, func(srv *mcp.Server) {
			mcp.AddTool(srv, &mcp.Tool{Name: "get_info", Description: "Info"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{}, nil, nil
			})
		}), nil
	}

	// Model stops without calling submit_hydration -> INCOMPLETE.
	rStop := &Runner{
		ConfigPath:   cfgPath,
		TransportFor: makeTransport,
		LLM: &fakeLLM{
			fn: func(context.Context, int, *model.LLMRequest) (*model.LLMResponse, error) {
				return &model.LLMResponse{
					Content: &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "done"}}},
				}, nil
			},
		},
	}
	stopRun, err := rStop.RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{
		Prompt:       "hi",
		AllowedTools: []string{"a/get_info"},
	})
	if err != nil || !stopRun.Incomplete || stopRun.Envelope.Status != "INCOMPLETE" {
		t.Fatalf("stopRun = (%+v, %v), want INCOMPLETE", stopRun, err)
	}

	// Transient LLM error -> INCOMPLETE.
	rTrans := &Runner{
		ConfigPath:   cfgPath,
		TransportFor: makeTransport,
		LLM: &fakeLLM{
			fn: func(context.Context, int, *model.LLMRequest) (*model.LLMResponse, error) {
				return nil, &genai.APIError{Code: 429, Message: "rate limit"}
			},
		},
	}
	transRun, err := rTrans.RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{
		Prompt:       "hi",
		AllowedTools: []string{"a/get_info"},
	})
	if err != nil || !transRun.Incomplete || transRun.Envelope.Status != "INCOMPLETE" {
		t.Fatalf("transRun = (%+v, %v), want INCOMPLETE", transRun, err)
	}

	// Permanent LLM error -> ERROR (scrubbed of both credentials and signed URL queries).
	synTok := "gh" + "p_" + strings.Repeat("q", 36)
	rPerm := &Runner{
		ConfigPath:   cfgPath,
		TransportFor: makeTransport,
		LLM: &fakeLLM{
			fn: func(context.Context, int, *model.LLMRequest) (*model.LLMResponse, error) {
				return nil, errors.New("GET https://api.example.com/v1?sig=signed-err-query failed for " + synTok)
			},
		},
	}
	permRun, err := rPerm.RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{
		Prompt:       "hi",
		AllowedTools: []string{"a/get_info"},
	})
	if err != nil || permRun.Envelope.Status != "ERROR" || strings.Contains(string(permRun.Envelope.Error), synTok) || strings.Contains(string(permRun.Envelope.Error), "signed-err-query") {
		t.Fatalf("fixture adk-mcp-perm-error: status=%q err=%v; want scrubbed ERROR", permRun.Envelope.Status, err)
	}
	if got := resolveTurnBudget(2*time.Minute, 30*time.Second); got != 30*time.Second {
		t.Fatalf("resolveTurnBudget(2m, 30s) = %s, want 30s", got)
	}
	if got := resolveTurnBudget(2*time.Minute, 5*time.Minute); got != 5*time.Minute {
		t.Fatalf("resolveTurnBudget(2m, 5m) = %s, want 5m", got)
	}

	// Timeout -> TIMEOUT with TimedOut > 0.
	rTimeout := &Runner{
		ConfigPath:   cfgPath,
		TransportFor: makeTransport,
		LLM: &fakeLLM{
			fn: func(ctx context.Context, _ int, _ *model.LLMRequest) (*model.LLMResponse, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		},
	}
	toRun, err := rTimeout.RunMCPTurn(context.Background(), agentrt.MCPTurnRequest{
		Prompt:       "hi",
		AllowedTools: []string{"a/get_info"},
		Timeout:      30 * time.Millisecond,
		MaxDuration:  30 * time.Millisecond,
	})
	if err != nil || toRun.TimedOut != 30*time.Millisecond || toRun.Envelope.Status != "TIMEOUT" {
		t.Fatalf("toRun = (%+v, %v), want TIMEOUT", toRun, err)
	}

	// Canceled parent context -> CANCELED + ctx.Err().
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	cRun, err := rTimeout.RunMCPTurn(cctx, agentrt.MCPTurnRequest{
		Prompt:       "hi",
		AllowedTools: []string{"a/get_info"},
	})
	if !errors.Is(err, context.Canceled) || cRun.Envelope.Status != "CANCELED" {
		t.Fatalf("cRun = (%+v, %v), want CANCELED", cRun, err)
	}
}
