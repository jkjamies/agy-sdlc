// Package models gives ADK the models the planner's agents run on:
// Ollama on this machine, through a small adapter over its HTTP API, and
// Gemini through genai at cutover. With internal/planner/planner it is the
// only code that imports ADK or genai, and the worker links neither: a test
// holds both lines.
package models

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"
)

// Config chooses the models: a fast one for triage, a stronger one for plans.
type Config struct {
	Provider string `json:"provider"` // "ollama" or "gemini"
	Host     string `json:"host,omitempty"`
	Fast     string `json:"fast"`
	Strong   string `json:"strong"`
	NumCtx   int    `json:"num_ctx,omitempty"` // Ollama's context window; 0 keeps its default
}

// Pair is the two models.
type Pair struct {
	Fast, Strong model.LLM
}

// Validate checks c as New does, without building anything, so a doctor
// passes only what New takes.
func (c Config) Validate() error {
	if c.Fast == "" || c.Strong == "" {
		return errors.New("models need fast and strong")
	}
	if c.NumCtx < 0 {
		return fmt.Errorf("num_ctx %d must not be negative", c.NumCtx)
	}
	switch c.Provider {
	case "ollama":
		return checkHost(c.host())
	case "gemini":
		return nil
	}
	return fmt.Errorf("model provider %q must be ollama or gemini", c.Provider)
}

// host is Ollama's address, by default the one it listens on.
func (c Config) host() string {
	if c.Host == "" {
		return "http://127.0.0.1:11434"
	}
	return c.Host
}

// New builds the configured pair. Gemini reads its project, location and
// credentials from genai's own environment variables.
func New(ctx context.Context, c Config) (Pair, error) {
	if err := c.Validate(); err != nil {
		return Pair{}, err
	}
	switch c.Provider {
	case "ollama":
		host := c.host()
		return Pair{Fast: Ollama{Host: host, Model: c.Fast, NumCtx: c.NumCtx}, Strong: Ollama{Host: host, Model: c.Strong, NumCtx: c.NumCtx}}, nil
	case "gemini":
		cfg := geminiClientConfig()
		fast, err := gemini.NewModel(ctx, c.Fast, cfg)
		if err != nil {
			return Pair{}, err
		}
		strong, err := gemini.NewModel(ctx, c.Strong, cfg)
		if err != nil {
			return Pair{}, err
		}
		return Pair{Fast: fast, Strong: strong}, nil
	}
	return Pair{}, fmt.Errorf("model provider %q must be ollama or gemini", c.Provider)
}

func geminiClientConfig() *genai.ClientConfig {
	if os.Getenv("GOOGLE_GENAI_API_VERSION") != "" {
		return &genai.ClientConfig{}
	}
	if usesVertexAI() {
		return &genai.ClientConfig{}
	}
	return &genai.ClientConfig{HTTPOptions: genai.HTTPOptions{APIVersion: "v1beta"}}
}

func usesVertexAI() bool {
	if val, ok := os.LookupEnv("GOOGLE_GENAI_USE_ENTERPRISE"); ok {
		return envTrue(val)
	}
	if val, ok := os.LookupEnv("GOOGLE_GENAI_USE_VERTEXAI"); ok {
		return envTrue(val)
	}
	return false
}

func envTrue(val string) bool {
	return strings.EqualFold(val, "1") || strings.EqualFold(val, "true")
}

// Missing lists the configured models that Ollama hasn't pulled, asking
// its /api/tags, so a doctor can say so before triage fails on it. Gemini
// isn't asked: genai's credentials come from its environment.
func Missing(ctx context.Context, c Config) ([]string, error) {
	if c.Provider != "ollama" {
		return nil, nil
	}
	host := c.host()
	if err := checkHost(host); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(host, "/")+"/api/tags", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ask Ollama at %s for its models: %w", host, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Ollama at %s answered %s", host, resp.Status)
	}
	var tags struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tags); err != nil {
		return nil, fmt.Errorf("Ollama's model list: %w", err)
	}
	have := map[string]bool{}
	for _, m := range tags.Models {
		have[m.Name] = true
		// A model pulled without a tag is listed as :latest.
		have[strings.TrimSuffix(m.Name, ":latest")] = true
	}
	var missing []string
	for _, m := range []string{c.Fast, c.Strong} {
		if !have[m] && !slices.Contains(missing, m) {
			missing = append(missing, m)
		}
	}
	return missing, nil
}

// checkHost allows Ollama on this machine over http, or anywhere over
// https: tickets travel in every request.
func checkHost(host string) error {
	u, err := url.Parse(host)
	if err == nil && u.User != nil {
		// Not quoted: what it holds can be a password.
		return errors.New("ollama host must name no user or password")
	}
	if err != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("ollama host %q must be a scheme and a host, such as http://127.0.0.1:11434", host)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if h := u.Hostname(); h == "localhost" || net.ParseIP(h).IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("ollama host %q must be on this machine, or use https", host)
}

// Ollama is a model served by Ollama's /api/chat. It covers what the
// orchestrator's agents use: a system instruction, user and model turns, and
// JSON output against a schema. It has no tool support, and refuses requests
// that need it rather than ignore them.
type Ollama struct {
	Host   string
	Model  string
	NumCtx int
	HTTP   *http.Client
}

var _ model.LLM = Ollama{}

func (o Ollama) Name() string { return o.Model }

// Capabilities reports Ollama's resolved ADK capabilities (zero value: Ollama
// does not accept native output schemas together with tool declarations).
func (o Ollama) Capabilities() model.Capabilities { return model.Capabilities{} }

// maxAnswer caps what a model may say, so a runaway answer can't fill
// memory. Errors are read and quoted only in part: they end up in records
// and logs.
const (
	maxAnswer  = 1 << 20
	maxError   = 64 << 10
	maxErrText = 300
)

// clip shortens an error's text to maxErrText bytes.
func clip(s string) string {
	if len(s) <= maxErrText {
		return s
	}
	n := maxErrText
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

type ollamaMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ollamaRequest struct {
	Model    string          `json:"model"`
	Messages []ollamaMessage `json:"messages"`
	Stream   bool            `json:"stream"`
	Format   any             `json:"format,omitempty"`
	Options  map[string]any  `json:"options,omitempty"`
	// Truncate and Shift are always false. By default Ollama fits a prompt
	// that is too long by dropping its start, the instruction with it, and
	// keeps generating by dropping more; a long ticket would then be all
	// the model sees. Off, an oversized prompt is an error instead.
	Truncate *bool `json:"truncate,omitempty"`
	Shift    *bool `json:"shift,omitempty"`
}

type ollamaChunk struct {
	Message         ollamaMessage `json:"message"`
	Done            bool          `json:"done"`
	DoneReason      string        `json:"done_reason"`
	PromptEvalCount int32         `json:"prompt_eval_count"`
	EvalCount       int32         `json:"eval_count"`
	Error           string        `json:"error"`
}

// GenerateContent sends one chat request. Ollama always streams here, as
// lines of JSON, because a buffered answer only arrives once it is complete,
// and a long one can outlast the response timeout. With stream, every line
// is passed on as a partial response; the last response is complete either way.
func (o Ollama) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		body, err := o.request(req)
		if err != nil {
			yield(nil, err)
			return
		}
		b, err := json.Marshal(body)
		if err != nil {
			yield(nil, err)
			return
		}
		hr, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(o.Host, "/")+"/api/chat", bytes.NewReader(b))
		if err != nil {
			yield(nil, err)
			return
		}
		hr.Header.Set("Content-Type", "application/json")
		hc := o.HTTP
		if hc == nil {
			hc = &http.Client{}
		}
		resp, err := hc.Do(hr)
		if err != nil {
			yield(nil, fmt.Errorf("ollama: %w", err))
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			var e ollamaChunk
			_ = json.NewDecoder(io.LimitReader(resp.Body, maxError)).Decode(&e)
			yield(nil, fmt.Errorf("ollama %s: %d: %s", o.Model, resp.StatusCode, clip(e.Error)))
			return
		}
		var text strings.Builder
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
		for sc.Scan() {
			var c ollamaChunk
			if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
				yield(nil, fmt.Errorf("ollama: unreadable line: %w", err))
				return
			}
			if c.Error != "" {
				yield(nil, fmt.Errorf("ollama %s: %s", o.Model, clip(c.Error)))
				return
			}
			text.WriteString(c.Message.Content)
			if text.Len() > maxAnswer {
				yield(nil, fmt.Errorf("ollama %s: the answer passed %d bytes", o.Model, maxAnswer))
				return
			}
			if stream && c.Message.Content != "" && !c.Done {
				if !yield(&model.LLMResponse{Content: genai.NewContentFromText(c.Message.Content, genai.RoleModel), Partial: true}, nil) {
					return
				}
			}
			if c.Done {
				promptTokens := max(c.PromptEvalCount, 0)
				evalTokens := max(c.EvalCount, 0)
				final := &model.LLMResponse{
					Content: genai.NewContentFromText(text.String(), genai.RoleModel), TurnComplete: true,
					FinishReason: genai.FinishReasonStop,
					UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
						PromptTokenCount: promptTokens, CandidatesTokenCount: evalTokens, TotalTokenCount: promptTokens + evalTokens,
					},
				}
				if c.DoneReason == "length" {
					final.FinishReason = genai.FinishReasonMaxTokens
				}
				yield(final, nil)
				return
			}
		}
		if err := sc.Err(); err != nil {
			yield(nil, fmt.Errorf("ollama: %w", err))
			return
		}
		yield(nil, errors.New("ollama: the stream ended before the answer was done"))
	}
}

// request turns an ADK request into Ollama's chat request.
func (o Ollama) request(req *model.LLMRequest) (ollamaRequest, error) {
	if len(req.Tools) > 0 {
		return ollamaRequest{}, errors.New("ollama adapter: tools aren't supported")
	}
	off := false
	out := ollamaRequest{Model: o.Model, Stream: true, Options: map[string]any{}, Truncate: &off, Shift: &off}
	if req.Model != "" {
		out.Model = req.Model
	}
	if o.NumCtx > 0 {
		out.Options["num_ctx"] = o.NumCtx
	}
	if c := req.Config; c != nil {
		if c.SystemInstruction != nil {
			if t := text(c.SystemInstruction); t != "" {
				out.Messages = append(out.Messages, ollamaMessage{Role: "system", Content: t})
			}
		}
		switch {
		case c.ResponseSchema != nil:
			out.Format = JSONSchema(c.ResponseSchema)
		case c.ResponseMIMEType == "application/json":
			out.Format = "json"
		}
		if c.Temperature != nil {
			out.Options["temperature"] = *c.Temperature
		}
	}
	for _, content := range req.Contents {
		if content == nil {
			continue
		}
		for _, p := range content.Parts {
			if p.FunctionCall != nil || p.FunctionResponse != nil {
				return ollamaRequest{}, errors.New("ollama adapter: function calls aren't supported")
			}
		}
		role := "user"
		if content.Role == genai.RoleModel {
			role = "assistant"
		}
		out.Messages = append(out.Messages, ollamaMessage{Role: role, Content: text(content)})
	}
	return out, nil
}

func text(c *genai.Content) string {
	var b strings.Builder
	for _, p := range c.Parts {
		if p != nil && p.Text != "" && !p.Thought {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// JSONSchema turns a genai schema into the JSON Schema Ollama's format field
// takes.
func JSONSchema(s *genai.Schema) map[string]any {
	if s == nil {
		return nil
	}
	out := map[string]any{}
	if s.Type != "" {
		out["type"] = strings.ToLower(string(s.Type))
	}
	if s.Description != "" {
		out["description"] = s.Description
	}
	if len(s.Enum) > 0 {
		out["enum"] = s.Enum
	}
	if len(s.Required) > 0 {
		out["required"] = s.Required
	}
	if s.Items != nil {
		out["items"] = JSONSchema(s.Items)
	}
	if len(s.Properties) > 0 {
		props := map[string]any{}
		for k, v := range s.Properties {
			props[k] = JSONSchema(v)
		}
		out["properties"] = props
	}
	if s.MaxLength != nil {
		out["maxLength"] = *s.MaxLength
	}
	if s.MaxItems != nil {
		out["maxItems"] = *s.MaxItems
	}
	return out
}
