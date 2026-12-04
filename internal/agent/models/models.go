// Package models builds ADK model.LLM values and lists available models for
// the official Gemini Developer API and Vertex AI backends. With
// internal/agent/adk and internal/agent/adk/mcp it is the only code that
// imports ADK or genai, and it is the only package allowed to import
// cloud.google.com/go/auth for private Vertex AI credential files and
// Application Default Credentials checks.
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

	"cloud.google.com/go/auth"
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
	DefaultModel         = "gemini-3.1-pro-preview"
	DefaultPlanModel     = "gemini-3.1-pro-preview"
	DefaultHydratorModel = "gemini-3.5-flash"
)

const (
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	maxSecretFileBytes = 1 << 20
)

// Config configures the Gemini Developer API or Vertex AI backend and optional
// ADK runtime defaults for model execution.
type Config struct {
	Provider        string `json:"provider"` // "gemini" or "vertex"
	APIKeyFile      string `json:"api_key_file,omitempty"`
	Project         string `json:"project,omitempty"`
	Location        string `json:"location,omitempty"`
	CredentialsFile string `json:"credentials_file,omitempty"`
	DefaultModel    string `json:"default_model,omitempty"`
	PlanModel       string `json:"plan_model,omitempty"`
	HydratorModel   string `json:"hydrator_model,omitempty"`
	MaxSteps        int    `json:"max_steps,omitempty"`
	MCPConfigFile   string `json:"mcp_config_file,omitempty"`
}

// ValidateProvider checks the provider configuration and any configured
// private credential files.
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

// Validate checks c's provider settings, private secret files, optional model
// defaults, and max_steps bound.
func (c Config) Validate() error {
	if err := c.ValidateProvider(); err != nil {
		return err
	}
	for _, field := range []struct {
		name, val string
	}{
		{"default_model", c.DefaultModel},
		{"plan_model", c.PlanModel},
		{"hydrator_model", c.HydratorModel},
	} {
		v := strings.TrimSpace(field.val)
		if v != "" && !repoconfig.ValidModel(v) {
			return fmt.Errorf("%s %q is not a valid model ID", field.name, field.val)
		}
	}
	if c.MaxSteps < 0 {
		return fmt.Errorf("max_steps %d must be non-negative", c.MaxSteps)
	}
	return nil
}

// CheckAuth verifies that c has valid provider configuration and usable
// credentials (a private Gemini API key file or environment key, a private
// Vertex service-account file, or Application Default Credentials) without
// mutating process environment variables or returning secret contents. It
// returns a short non-secret label naming the resolved credential source.
func (c Config) CheckAuth() (string, error) {
	if err := c.ValidateProvider(); err != nil {
		return "", err
	}
	switch c.Provider {
	case ProviderGemini:
		if strings.TrimSpace(c.APIKeyFile) != "" {
			return "api_key_file", nil
		}
		if strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" {
			return "GEMINI_API_KEY", nil
		}
		if strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")) != "" {
			return "GOOGLE_API_KEY", nil
		}
		return "", errors.New("Gemini provider requires api_key_file, GEMINI_API_KEY, or GOOGLE_API_KEY")
	case ProviderVertex:
		if strings.TrimSpace(c.CredentialsFile) != "" {
			if _, err := c.clientConfig(); err != nil {
				return "", err
			}
			return "credentials_file", nil
		}
		if _, err := credentials.DetectDefault(&credentials.DetectOptions{Scopes: []string{cloudPlatformScope}}); err != nil {
			return "", fmt.Errorf("vertex Application Default Credentials not found: %w", err)
		}
		return "ADC", nil
	default:
		return "", fmt.Errorf("model provider %q must be %s or %s", c.Provider, ProviderGemini, ProviderVertex)
	}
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
	if p := strings.TrimSpace(c.MCPConfigFile); p != "" {
		files = append(files, expandHome(p))
	}
	return files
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
		id := strings.TrimSpace(m.Name)
		id = strings.TrimPrefix(id, "publishers/google/models/")
		id = strings.TrimPrefix(id, "models/")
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
		project := strings.TrimSpace(c.Project)
		cc := &genai.ClientConfig{
			Backend:  genai.BackendVertexAI,
			Project:  project,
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
			cc.Credentials = alignQuotaProject(creds, project)
		} else {
			creds, err := credentials.DetectDefault(&credentials.DetectOptions{
				Scopes: []string{cloudPlatformScope},
			})
			if err != nil {
				return nil, fmt.Errorf("load vertex Application Default Credentials: %w", err)
			}
			cc.Credentials = alignQuotaProject(creds, project)
		}
		return cc, nil
	default:
		return nil, fmt.Errorf("model provider %q must be %s or %s", c.Provider, ProviderGemini, ProviderVertex)
	}
}

// alignQuotaProject wraps creds so that when credentials carry a default quota
// project (such as local gcloud authorized_user ADC) and
// GOOGLE_CLOUD_QUOTA_PROJECT is not explicitly set, Vertex AI requests bill
// quota against project rather than an unrelated ADC default project. Service
// accounts and metadata credentials with an empty quota project are left
// untouched.
func alignQuotaProject(creds *auth.Credentials, project string) *auth.Credentials {
	if creds == nil || project == "" || strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_QUOTA_PROJECT")) != "" {
		return creds
	}
	return auth.NewCredentials(&auth.CredentialsOptions{
		TokenProvider:          creds,
		JSON:                   creds.JSON(),
		ProjectIDProvider:      auth.CredentialsPropertyFunc(creds.ProjectID),
		UniverseDomainProvider: auth.CredentialsPropertyFunc(creds.UniverseDomain),
		QuotaProjectIDProvider: auth.CredentialsPropertyFunc(func(ctx context.Context) (string, error) {
			q, err := creds.QuotaProjectID(ctx)
			if err != nil || q == "" {
				return q, err
			}
			return project, nil
		}),
	})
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
