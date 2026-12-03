// Package models builds ADK model.LLM values and lists available models for
// the official Gemini Developer API and Vertex AI backends. With
// internal/agent/adk and internal/planner/planner it is the only code that
// imports ADK or genai, and it is the only package allowed to import
// cloud.google.com/go/auth for private Vertex AI credential files.
package models

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"cloud.google.com/go/auth/credentials"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/genai"
)

// Supported ADK model providers.
const (
	ProviderGemini = "gemini"
	ProviderVertex = "vertex"
)

// Built-in ADK model defaults for Gemini Developer API and Vertex AI.
const (
	DefaultModel         = "gemini-2.5-pro"
	DefaultPlanModel     = "gemini-2.5-pro"
	DefaultHydratorModel = "gemini-2.5-flash"
)

const (
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	maxSecretFileBytes = 1 << 20
)

// Config configures the Gemini Developer API or Vertex AI backend for ADK
// models. Fast and Strong remain for legacy planner pair construction until
// unified runtime configuration replaces them.
type Config struct {
	Provider        string `json:"provider"` // "gemini" or "vertex"
	APIKeyFile      string `json:"api_key_file,omitempty"`
	Project         string `json:"project,omitempty"`
	Location        string `json:"location,omitempty"`
	CredentialsFile string `json:"credentials_file,omitempty"`
	Fast            string `json:"fast,omitempty"`
	Strong          string `json:"strong,omitempty"`
}

// Pair is the two models used by legacy planner configuration.
type Pair struct {
	Fast, Strong model.LLM
}

// ValidateProvider checks the provider configuration and any configured
// private credential files without requiring legacy Fast/Strong model names.
func (c Config) ValidateProvider() error {
	switch c.Provider {
	case ProviderGemini:
		if strings.TrimSpace(c.APIKeyFile) != "" {
			if _, err := readPrivateSecret(c.APIKeyFile); err != nil {
				return fmt.Errorf("api_key_file: %w", err)
			}
		}
		return nil
	case ProviderVertex:
		if strings.TrimSpace(c.Project) == "" || strings.TrimSpace(c.Location) == "" {
			return errors.New("vertex provider requires project and location")
		}
		if strings.TrimSpace(c.CredentialsFile) != "" {
			if _, err := readPrivateSecret(c.CredentialsFile); err != nil {
				return fmt.Errorf("credentials_file: %w", err)
			}
		}
		return nil
	default:
		return fmt.Errorf("model provider %q must be %s or %s", c.Provider, ProviderGemini, ProviderVertex)
	}
}

// Validate checks c as New does, without building anything, so doctor passes
// only what New takes.
func (c Config) Validate() error {
	if c.Fast == "" || c.Strong == "" {
		return errors.New("models need fast and strong")
	}
	return c.ValidateProvider()
}

// SecretFiles returns the expanded paths of any configured credential files so
// callers can deny them to sandboxed checks.
func (c Config) SecretFiles() []string {
	var files []string
	if p := strings.TrimSpace(c.APIKeyFile); p != "" {
		files = append(files, expandHome(p))
	}
	if p := strings.TrimSpace(c.CredentialsFile); p != "" {
		files = append(files, expandHome(p))
	}
	return files
}

// New builds the configured Fast/Strong model pair for legacy planner wiring.
func New(ctx context.Context, c Config) (Pair, error) {
	if err := c.Validate(); err != nil {
		return Pair{}, err
	}
	cc, err := c.clientConfig()
	if err != nil {
		return Pair{}, err
	}
	fast, err := gemini.NewModel(ctx, c.Fast, cc)
	if err != nil {
		return Pair{}, err
	}
	strong, err := gemini.NewModel(ctx, c.Strong, cc)
	if err != nil {
		return Pair{}, err
	}
	return Pair{Fast: fast, Strong: strong}, nil
}

// NewModel builds one ADK model.LLM for modelName using c's provider backend.
func NewModel(ctx context.Context, c Config, modelName string) (model.LLM, error) {
	if err := c.ValidateProvider(); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(modelName)
	if name == "" || !repoconfig.ValidModel(name) {
		return nil, fmt.Errorf("invalid model name %q", modelName)
	}
	cc, err := c.clientConfig()
	if err != nil {
		return nil, err
	}
	return gemini.NewModel(ctx, name, cc)
}

// List asks the configured genai backend for the models it can serve.
func List(ctx context.Context, c Config) ([]agentrt.Model, error) {
	if err := c.ValidateProvider(); err != nil {
		return nil, err
	}
	cc, err := c.clientConfig()
	if err != nil {
		return nil, err
	}
	client, err := genai.NewClient(ctx, cc)
	if err != nil {
		return nil, fmt.Errorf("create genai client: %w", err)
	}
	seen := map[string]bool{}
	var out []agentrt.Model
	for m, err := range client.Models.All(ctx) {
		if err != nil {
			return nil, fmt.Errorf("list models: %w", err)
		}
		if m == nil {
			continue
		}
		if len(m.SupportedActions) > 0 && !slices.Contains(m.SupportedActions, "generateContent") {
			continue
		}
		id := strings.TrimPrefix(strings.TrimSpace(m.Name), "models/")
		if !repoconfig.ValidModel(id) || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, agentrt.Model{ID: id, Label: strings.TrimSpace(m.DisplayName)})
	}
	slices.SortFunc(out, func(a, b agentrt.Model) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (c Config) clientConfig() (*genai.ClientConfig, error) {
	switch c.Provider {
	case ProviderGemini:
		key, err := c.geminiAPIKey()
		if err != nil {
			return nil, err
		}
		cc := &genai.ClientConfig{
			APIKey:  key,
			Backend: genai.BackendGeminiAPI,
		}
		if os.Getenv("GOOGLE_GENAI_API_VERSION") == "" {
			cc.HTTPOptions = genai.HTTPOptions{APIVersion: "v1beta"}
		}
		return cc, nil
	case ProviderVertex:
		cc := &genai.ClientConfig{
			Backend:  genai.BackendVertexAI,
			Project:  strings.TrimSpace(c.Project),
			Location: strings.TrimSpace(c.Location),
		}
		if strings.TrimSpace(c.CredentialsFile) != "" {
			raw, err := readPrivateSecret(c.CredentialsFile)
			if err != nil {
				return nil, fmt.Errorf("credentials_file: %w", err)
			}
			creds, err := credentials.DetectDefault(&credentials.DetectOptions{
				Scopes:          []string{cloudPlatformScope},
				CredentialsJSON: raw,
			})
			if err != nil {
				return nil, fmt.Errorf("load vertex credentials from %s: %w", c.CredentialsFile, err)
			}
			cc.Credentials = creds
		}
		return cc, nil
	default:
		return nil, fmt.Errorf("model provider %q must be %s or %s", c.Provider, ProviderGemini, ProviderVertex)
	}
}

func (c Config) geminiAPIKey() (string, error) {
	if strings.TrimSpace(c.APIKeyFile) != "" {
		raw, err := readPrivateSecret(c.APIKeyFile)
		if err != nil {
			return "", fmt.Errorf("api_key_file: %w", err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	if key := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); key != "" {
		return key, nil
	}
	if key := strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")); key != "" {
		return key, nil
	}
	return "", errors.New("Gemini provider requires api_key_file, GEMINI_API_KEY, or GOOGLE_API_KEY")
}

func readPrivateSecret(p string) ([]byte, error) {
	expanded := expandHome(strings.TrimSpace(p))
	if expanded == "" {
		return nil, errors.New("secret file path is empty")
	}
	f, err := os.OpenFile(expanded, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", p, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", p, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", p)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return nil, fmt.Errorf("%s must be owned by the current user", p)
	}
	if info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return nil, fmt.Errorf("%s has mode %04o; must be readable only by its owner (such as 0400 or 0600)", p, info.Mode().Perm())
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSecretFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	if len(raw) > maxSecretFileBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", p, maxSecretFileBytes)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("%s is empty", p)
	}
	return raw, nil
}

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, rest)
		}
	}
	return p
}
