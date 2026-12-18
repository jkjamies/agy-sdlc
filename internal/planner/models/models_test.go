package models

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// fakeOllama answers /api/chat with lines, and keeps the request it got.
func fakeOllama(t *testing.T, status int, lines ...string) (*httptest.Server, *map[string]any) {
	got := &map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, got)
		w.WriteHeader(status)
		for _, l := range lines {
			io.WriteString(w, l+"\n")
		}
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func schema() *genai.Schema {
	return &genai.Schema{Type: genai.TypeObject, Required: []string{"ok"}, Properties: map[string]*genai.Schema{
		"ok":   {Type: genai.TypeBoolean},
		"kind": {Type: genai.TypeString, Enum: []string{"docs", "bugfix"}},
	}}
}

func request() *model.LLMRequest {
	temp := float32(0)
	return &model.LLMRequest{
		Contents: []*genai.Content{genai.NewContentFromText("the ticket", genai.RoleUser), genai.NewContentFromText("earlier answer", genai.RoleModel)},
		Config: &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText("you triage", genai.RoleUser),
			ResponseSchema:    schema(), ResponseMIMEType: "application/json", Temperature: &temp,
		},
	}
}

func collect(t *testing.T, seq func(func(*model.LLMResponse, error) bool)) ([]*model.LLMResponse, error) {
	t.Helper()
	var out []*model.LLMResponse
	for r, err := range seq {
		if err != nil {
			return out, err
		}
		out = append(out, r)
	}
	return out, nil
}

func TestOllamaStreamsAndCompletes(t *testing.T) {
	srv, got := fakeOllama(t, 200,
		`{"message":{"role":"assistant","content":"{\"ok\":"}}`,
		`{"message":{"role":"assistant","content":"true}"}}`,
		`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":12,"eval_count":5}`)
	o := Ollama{Host: srv.URL, Model: "gemma4:12b", NumCtx: 8192}
	resps, err := collect(t, o.GenerateContent(context.Background(), request(), true))
	if err != nil {
		t.Fatal(err)
	}
	if len(resps) != 3 || !resps[0].Partial || !resps[2].TurnComplete || resps[2].Partial {
		t.Fatalf("responses = %d, partial %v, complete %v", len(resps), resps[0].Partial, resps[len(resps)-1].TurnComplete)
	}
	final := resps[2]
	if text(final.Content) != `{"ok":true}` || final.UsageMetadata.TotalTokenCount != 17 || final.FinishReason != genai.FinishReasonStop {
		t.Fatalf("final = %q, usage %+v", text(final.Content), final.UsageMetadata)
	}
	// The request carries the system instruction, both turns, the schema and the options.
	msgs := (*got)["messages"].([]any)
	roles := []string{}
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, ",") != "system,user,assistant" {
		t.Fatalf("roles = %v", roles)
	}
	format := (*got)["format"].(map[string]any)
	if format["type"] != "object" || format["properties"].(map[string]any)["kind"].(map[string]any)["enum"] == nil {
		t.Fatalf("format = %v", format)
	}
	opts := (*got)["options"].(map[string]any)
	if opts["num_ctx"].(float64) != 8192 || opts["temperature"].(float64) != 0 || (*got)["stream"] != true {
		t.Fatalf("options = %v", opts)
	}
	// A prompt too long for the context must fail, never lose its start.
	if (*got)["truncate"] != false || (*got)["shift"] != false {
		t.Fatalf("truncate = %v, shift = %v; both must be sent, and false", (*got)["truncate"], (*got)["shift"])
	}
}

func TestOllamaWithoutStreamingYieldsOnlyTheAnswer(t *testing.T) {
	srv, _ := fakeOllama(t, 200, `{"message":{"content":"a"}}`, `{"message":{"content":"b"},"done":true}`)
	resps, err := collect(t, Ollama{Host: srv.URL, Model: "m"}.GenerateContent(context.Background(), request(), false))
	if err != nil || len(resps) != 1 || text(resps[0].Content) != "ab" {
		t.Fatalf("responses = %v, %v", resps, err)
	}
}

func TestOllamaFailures(t *testing.T) {
	cases := map[string]struct {
		status int
		lines  []string
		req    *model.LLMRequest
		want   string
	}{
		"status":         {404, []string{`{"error":"model \"x\" not found"}`}, request(), "not found"},
		"error line":     {200, []string{`{"error":"out of memory"}`}, request(), "out of memory"},
		"unfinished":     {200, []string{`{"message":{"content":"a"}}`}, request(), "ended before"},
		"unreadable":     {200, []string{`not json`}, request(), "unreadable"},
		"tools":          {200, nil, &model.LLMRequest{Tools: map[string]any{"read_file": nil}}, "tools"},
		"function calls": {200, nil, &model.LLMRequest{Contents: []*genai.Content{{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{Name: "x"}}}}}}, "function calls"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			srv, _ := fakeOllama(t, c.status, c.lines...)
			_, err := collect(t, Ollama{Host: srv.URL, Model: "m"}.GenerateContent(context.Background(), c.req, true))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestOllamaErrorsAreBounded(t *testing.T) {
	for name, c := range map[string]struct{ status, size int }{
		"status, quoted":   {500, 32 << 10},
		"status, past cap": {500, 8 << 20},
		"error line":       {200, 1 << 20},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := fakeOllama(t, c.status, `{"error":"`+strings.Repeat("e", c.size)+`"}`)
			_, err := collect(t, Ollama{Host: srv.URL, Model: "m"}.GenerateContent(context.Background(), request(), true))
			if err == nil || len(err.Error()) > 2*maxErrText {
				t.Fatalf("error is %d bytes; a server's error must be quoted only in part", len(err.Error()))
			}
		})
	}
}

func TestOllamaCapsTheAnswer(t *testing.T) {
	big := strings.Repeat("x", 64*1024)
	var lines []string
	for i := 0; i <= maxAnswer/len(big); i++ {
		lines = append(lines, `{"message":{"content":"`+big+`"}}`)
	}
	srv, _ := fakeOllama(t, 200, lines...)
	if _, err := collect(t, Ollama{Host: srv.URL, Model: "m"}.GenerateContent(context.Background(), request(), false)); err == nil || !strings.Contains(err.Error(), "passed") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewChoosesAProvider(t *testing.T) {
	p, err := New(context.Background(), Config{Provider: "ollama", Fast: "gemma4:12b", Strong: "gemma4:26b"})
	if err != nil || p.Fast.Name() != "gemma4:12b" || p.Strong.Name() != "gemma4:26b" {
		t.Fatalf("New() = %+v, %v", p, err)
	}
	if p.Fast.(Ollama).Host != "http://127.0.0.1:11434" {
		t.Fatalf("host = %q", p.Fast.(Ollama).Host)
	}
	if p.Fast.Capabilities() != (model.Capabilities{}) {
		t.Fatalf("Capabilities() = %+v; want zero value", p.Fast.Capabilities())
	}
	for _, bad := range []Config{{Provider: "ollama", Fast: "x"}, {Provider: "claude", Fast: "x", Strong: "y"}} {
		if _, err := New(context.Background(), bad); err == nil {
			t.Errorf("New(%+v) succeeded", bad)
		}
	}
}

func TestOllamaHostsAreLocalOrHTTPS(t *testing.T) {
	for host, ok := range map[string]bool{
		"http://127.0.0.1:11434":     true,
		"http://localhost:11434":     true,
		"http://[::1]:11434/":        true,
		"https://ollama.example.com": true,
		"http://ollama.example.com":  false, // tickets in clear text
		"http://10.0.0.5:11434":      false,
		"http://user:pw@127.0.0.1:1": false,
		"127.0.0.1:11434":            false,
		"http://127.0.0.1:11434/api": false,
	} {
		_, err := New(context.Background(), Config{Provider: "ollama", Host: host, Fast: "a", Strong: "b"})
		if (err == nil) != ok {
			t.Errorf("host %q: err = %v, want ok %v", host, err, ok)
		}
	}
	// A password in the host stays out of the message.
	if err := checkHost("http://user:s3cret@127.0.0.1:1"); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("checkHost() = %v", err)
	}
}

func TestValidateRefusesWhatNewRefuses(t *testing.T) {
	for _, c := range []Config{
		{Provider: "olama", Fast: "a", Strong: "b"},
		{Provider: "Ollama", Fast: "a", Strong: "b"},
		{Provider: "gemini"},
		{Provider: "ollama", Fast: "a", Strong: "b", NumCtx: -1},
		{Provider: "ollama", Host: "http://10.0.0.5:11434", Fast: "a", Strong: "b"},
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("Validate(%+v) passed", c)
		}
		if _, err := New(context.Background(), c); err == nil {
			t.Errorf("New(%+v) succeeded", c)
		}
	}
	for _, c := range []Config{{Provider: "ollama", Fast: "a", Strong: "b"}, {Provider: "gemini", Fast: "a", Strong: "b"}} {
		if err := c.Validate(); err != nil {
			t.Errorf("Validate(%+v) = %v", c, err)
		}
	}
}

func TestMissingNamesTheModelsOllamaHasntPulled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"models":[{"name":"gemma4:12b"},{"name":"qwen:latest"}]}`))
	}))
	defer srv.Close()
	got, err := Missing(context.Background(), Config{Provider: "ollama", Host: srv.URL, Fast: "gemma4:12b", Strong: "gemma4:26b"})
	if err != nil || len(got) != 1 || got[0] != "gemma4:26b" {
		t.Fatalf("Missing() = %q, %v", got, err)
	}
	// A model pulled without a tag is listed as :latest.
	if got, err := Missing(context.Background(), Config{Provider: "ollama", Host: srv.URL, Fast: "qwen", Strong: "gemma4:12b"}); err != nil || len(got) != 0 {
		t.Fatalf("Missing() = %q, %v", got, err)
	}
	if got, err := Missing(context.Background(), Config{Provider: "gemini", Fast: "a", Strong: "b"}); err != nil || got != nil {
		t.Fatalf("Missing(gemini) = %q, %v; genai isn't asked", got, err)
	}
	if _, err := Missing(context.Background(), Config{Provider: "ollama", Host: "http://example.com:11434", Fast: "a", Strong: "b"}); err == nil {
		t.Fatal("an Ollama elsewhere over plain http was asked")
	}
	if got := clip(strings.Repeat("a", 299) + "é"); got != strings.Repeat("a", 299)+"…" {
		t.Fatalf("clip(utf8 boundary) = %q", got)
	}
	if got := (Ollama{Model: "gemma4:12b"}).Name(); got != "gemma4:12b" {
		t.Fatalf("Ollama.Name() = %q", got)
	}
}

func TestOllamaGenerateContentClampsNegativeTokenCounts(t *testing.T) {
	srv, _ := fakeOllama(t, http.StatusOK,
		`{"message":{"content":"{\"ok\":true}"},"done":true,"done_reason":"stop","prompt_eval_count":-5,"eval_count":-2}`,
	)
	o := Ollama{Host: srv.URL, Model: "gemma4:12b"}
	var got []*model.LLMResponse
	for resp, err := range o.GenerateContent(context.Background(), &model.LLMRequest{Contents: genai.Text("hi")}, false) {
		if err != nil {
			t.Fatalf("GenerateContent() error = %v", err)
		}
		got = append(got, resp)
	}
	if len(got) != 1 || got[0].UsageMetadata == nil {
		t.Fatalf("responses = %+v", got)
	}
	if u := got[0].UsageMetadata; u.PromptTokenCount != 0 || u.CandidatesTokenCount != 0 || u.TotalTokenCount != 0 {
		t.Fatalf("UsageMetadata = %+v, want zeros", u)
	}
}

func unsetEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("Unsetenv(%q) error = %v", k, err)
		}
	}
}

func TestGeminiClientConfigPreservesAPIVersions(t *testing.T) {
	unsetEnv(t, "GOOGLE_GENAI_API_VERSION", "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_ENTERPRISE")

	if got := geminiClientConfig().HTTPOptions.APIVersion; got != "v1beta" {
		t.Fatalf("geminiClientConfig() APIVersion = %q, want v1beta", got)
	}

	t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "true")
	if got := geminiClientConfig().HTTPOptions.APIVersion; got != "" {
		t.Fatalf("geminiClientConfig(vertex=true) APIVersion = %q, want empty for genai v1beta1 default", got)
	}

	t.Setenv("GOOGLE_GENAI_USE_ENTERPRISE", "false")
	if got := geminiClientConfig().HTTPOptions.APIVersion; got != "v1beta" {
		t.Fatalf("geminiClientConfig(enterprise=false overriding vertex=true) APIVersion = %q, want v1beta", got)
	}

	t.Setenv("GOOGLE_GENAI_USE_ENTERPRISE", "1")
	if got := geminiClientConfig().HTTPOptions.APIVersion; got != "" {
		t.Fatalf("geminiClientConfig(enterprise=1) APIVersion = %q, want empty for genai v1beta1 default", got)
	}

	unsetEnv(t, "GOOGLE_GENAI_USE_ENTERPRISE", "GOOGLE_GENAI_USE_VERTEXAI")
	t.Setenv("GOOGLE_GENAI_API_VERSION", "v1")
	if got := geminiClientConfig().HTTPOptions.APIVersion; got != "" {
		t.Fatalf("geminiClientConfig(explicit version) APIVersion = %q, want empty so genai applies env", got)
	}
}

func TestGeminiNewUsesV1BetaByDefaultAndHonorsEnvOverride(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"{\"ok\":true}"}]}, "finishReason":"STOP"}]}`)
	}))
	t.Cleanup(srv.Close)

	unsetEnv(t, "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_ENTERPRISE", "GOOGLE_GENAI_API_VERSION", "GEMINI_API_KEY")
	t.Setenv("GOOGLE_API_KEY", "fake-test-key")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL)

	pair, err := New(context.Background(), Config{Provider: "gemini", Fast: "gemini-flash-latest", Strong: "gemini-2.5-pro"})
	if err != nil {
		t.Fatalf("New(gemini) error = %v", err)
	}
	resps, err := collect(t, pair.Fast.GenerateContent(context.Background(), &model.LLMRequest{Contents: genai.Text("hi")}, false))
	if err != nil || len(resps) != 1 {
		t.Fatalf("GenerateContent(v1beta) = %v, %v", resps, err)
	}
	if len(paths) != 1 || paths[0] != "/v1beta/models/gemini-flash-latest:generateContent" {
		t.Fatalf("request paths = %v, want [/v1beta/models/gemini-flash-latest:generateContent]", paths)
	}

	paths = nil
	t.Setenv("GOOGLE_GENAI_API_VERSION", "v1")
	pairV1, err := New(context.Background(), Config{Provider: "gemini", Fast: "gemini-2.5-flash", Strong: "gemini-2.5-pro"})
	if err != nil {
		t.Fatalf("New(gemini v1) error = %v", err)
	}
	if _, err := collect(t, pairV1.Fast.GenerateContent(context.Background(), &model.LLMRequest{Contents: genai.Text("hi")}, false)); err != nil {
		t.Fatalf("GenerateContent(v1) error = %v", err)
	}
	if len(paths) != 1 || paths[0] != "/v1/models/gemini-2.5-flash:generateContent" {
		t.Fatalf("request paths = %v, want [/v1/models/gemini-2.5-flash:generateContent]", paths)
	}
}
