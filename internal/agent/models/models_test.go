package models

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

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

func unsetEnv(t *testing.T, keys ...string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("Unsetenv(%q) error = %v", k, err)
		}
	}
}

func writeSecretFile(t *testing.T, dir, name, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeSyntheticServiceAccount(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemBlock := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	sa := map[string]any{
		"type":         "service_account",
		"project_id":   "demo-project",
		"private_key":  string(pemBlock),
		"client_email": "worker@demo-project.iam.gserviceaccount.com",
		"token_uri":    "https://oauth2.googleapis.com/token",
	}
	raw, err := json.Marshal(sa)
	if err != nil {
		t.Fatal(err)
	}
	return writeSecretFile(t, dir, "sa.json", string(raw), mode)
}

func TestValidateRefusesUnsupportedProvidersAndBadSecretFiles(t *testing.T) {
	dir := t.TempDir()
	key0400 := writeSecretFile(t, dir, "key-0400", "synthetic-test-key\n", 0o400)
	key0600 := writeSecretFile(t, dir, "key-0600", "synthetic-test-key\n", 0o600)
	key0644 := writeSecretFile(t, dir, "key-0644", "synthetic-test-key\n", 0o644)
	emptyKey := writeSecretFile(t, dir, "key-empty", "   \n", 0o600)
	sa0400 := writeSyntheticServiceAccount(t, dir, 0o400)
	sa0644 := writeSecretFile(t, dir, "sa-0644.json", `{"type":"service_account"}`, 0o644)

	fifo := filepath.Join(dir, "key.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []Config{
		{Provider: "ollama"},
		{Provider: "Gemini"},
		{Provider: ""},
		{Provider: ProviderGemini, APIKeyFile: key0644},
		{Provider: ProviderGemini, APIKeyFile: emptyKey},
		{Provider: ProviderGemini, APIKeyFile: fifo},
		{Provider: ProviderGemini, APIKeyFile: dir},
		{Provider: ProviderGemini, APIKeyFile: filepath.Join(dir, "missing")},
		{Provider: ProviderGemini, DefaultModel: "-bad"},
		{Provider: ProviderGemini, PlanModel: "--flag"},
		{Provider: ProviderGemini, HydratorModel: "has space"},
		{Provider: ProviderGemini, MaxSteps: -1},
		{Provider: ProviderVertex},
		{Provider: ProviderVertex, Project: "p"},
		{Provider: ProviderVertex, Location: "us-central1"},
		{Provider: ProviderVertex, Project: "p", Location: "us-central1", CredentialsFile: sa0644},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("Validate(%+v) passed, want error", bad)
		}
	}

	for _, good := range []Config{
		{Provider: ProviderGemini},
		{Provider: ProviderGemini, APIKeyFile: key0400, DefaultModel: DefaultModel, PlanModel: DefaultPlanModel, HydratorModel: DefaultHydratorModel, MaxSteps: 150},
		{Provider: ProviderGemini, APIKeyFile: key0600},
		{Provider: ProviderVertex, Project: "demo-project", Location: "us-central1"},
		{Provider: ProviderVertex, Project: "demo-project", Location: "global", CredentialsFile: sa0400, DefaultModel: "publishers/google/models/gemini-2.5-pro"},
	} {
		if err := good.Validate(); err != nil {
			t.Errorf("Validate(%+v) = %v, want nil", good, err)
		}
	}
}

func TestGeminiNewAndNewModelUseAPIKeyFileOrEnvAndKeepV1Beta(t *testing.T) {
	var gotPaths []string
	var gotKeys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		gotKeys = append(gotKeys, r.Header.Get("x-goog-api-key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"{\"ok\":true}"}]}, "finishReason":"STOP"}]}`)
	}))
	t.Cleanup(srv.Close)

	unsetEnv(t, "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_ENTERPRISE", "GOOGLE_GENAI_API_VERSION", "GEMINI_API_KEY", "GOOGLE_API_KEY")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL)

	dir := t.TempDir()
	keyVal := "synthetic-file-api-key-value"
	keyFile := writeSecretFile(t, dir, "gemini.key", keyVal+"\n", 0o400)

	// Without key file or env, NewModel fails without leaking anything.
	if _, err := NewModel(context.Background(), Config{Provider: ProviderGemini}, DefaultModel); err == nil {
		t.Fatal("NewModel without key succeeded, want error")
	}
	if _, err := NewModel(context.Background(), Config{Provider: ProviderGemini, APIKeyFile: keyFile}, "-bad"); err == nil {
		t.Fatal("NewModel with invalid model name succeeded, want error")
	}

	// APIKeyFile takes precedence and sends key over header on v1beta by default.
	llm, err := NewModel(context.Background(), Config{Provider: ProviderGemini, APIKeyFile: keyFile}, DefaultModel)
	if err != nil {
		t.Fatalf("NewModel(api_key_file) error = %v", err)
	}
	resps, err := collect(t, llm.GenerateContent(context.Background(), &model.LLMRequest{Contents: genai.Text("hi")}, false))
	if err != nil || len(resps) != 1 {
		t.Fatalf("GenerateContent(v1beta) = %v, %v", resps, err)
	}
	if len(gotPaths) != 1 || gotPaths[0] != "/v1beta/models/"+DefaultModel+":generateContent" || gotKeys[0] != keyVal {
		t.Fatalf("got paths=%v keys=%v", gotPaths, gotKeys)
	}

	// Env fallback works for both GEMINI_API_KEY and GOOGLE_API_KEY, honoring GOOGLE_GENAI_API_VERSION.
	gotPaths, gotKeys = nil, nil
	t.Setenv("GOOGLE_GENAI_API_VERSION", "v1")
	t.Setenv("GOOGLE_API_KEY", "synthetic-google-env-key")
	llmGoogle, err := NewModel(context.Background(), Config{Provider: ProviderGemini}, DefaultHydratorModel)
	if err != nil {
		t.Fatalf("NewModel(GOOGLE_API_KEY) error = %v", err)
	}
	if _, err := collect(t, llmGoogle.GenerateContent(context.Background(), &model.LLMRequest{Contents: genai.Text("hi")}, false)); err != nil {
		t.Fatalf("GenerateContent(v1) error = %v", err)
	}
	if len(gotPaths) != 1 || gotPaths[0] != "/v1/models/"+DefaultHydratorModel+":generateContent" || gotKeys[0] != "synthetic-google-env-key" {
		t.Fatalf("got paths=%v keys=%v", gotPaths, gotKeys)
	}

	gotPaths, gotKeys = nil, nil
	t.Setenv("GEMINI_API_KEY", "synthetic-gemini-env-key")
	llmEnv, err := NewModel(context.Background(), Config{Provider: ProviderGemini}, DefaultModel)
	if err != nil {
		t.Fatalf("NewModel(GEMINI_API_KEY) error = %v", err)
	}
	if _, err := collect(t, llmEnv.GenerateContent(context.Background(), &model.LLMRequest{Contents: genai.Text("hi")}, false)); err != nil {
		t.Fatalf("GenerateContent(GEMINI_API_KEY) error = %v", err)
	}
	if len(gotKeys) != 1 || gotKeys[0] != "synthetic-gemini-env-key" {
		t.Fatalf("got keys=%v, want GEMINI_API_KEY", gotKeys)
	}
}

func TestVertexCredentialsFileDoesNotMutateProcessEnv(t *testing.T) {
	unsetEnv(t, "GOOGLE_APPLICATION_CREDENTIALS")
	dir := t.TempDir()
	saPath := writeSyntheticServiceAccount(t, dir, 0o400)

	cfg := Config{
		Provider:        ProviderVertex,
		Project:         "demo-project",
		Location:        "us-central1",
		CredentialsFile: saPath,
	}
	cc, err := cfg.clientConfig()
	if err != nil {
		t.Fatalf("clientConfig(vertex) error = %v", err)
	}
	if cc.Backend != genai.BackendVertexAI || cc.Project != "demo-project" || cc.Location != "us-central1" || cc.Credentials == nil {
		t.Fatalf("clientConfig = %+v", cc)
	}
	if got := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"); got != "" {
		t.Fatalf("GOOGLE_APPLICATION_CREDENTIALS was mutated to %q", got)
	}

	llm, err := NewModel(context.Background(), cfg, "publishers/google/models/gemini-2.5-pro")
	if err != nil {
		t.Fatalf("NewModel(vertex) error = %v", err)
	}
	if llm.Name() != "publishers/google/models/gemini-2.5-pro" {
		t.Fatalf("Name() = %q", llm.Name())
	}

	// Corrupt JSON credentials file returns an error without leaking file contents.
	badSA := writeSecretFile(t, dir, "bad-sa.json", `{"not":"valid","secret":"do-not-print-me"}`, 0o600)
	if _, err := (Config{Provider: ProviderVertex, Project: "p", Location: "global", CredentialsFile: badSA}).clientConfig(); err == nil {
		t.Fatal("clientConfig(bad SA JSON) succeeded, want error")
	} else if strings.Contains(err.Error(), "do-not-print-me") {
		t.Fatalf("error leaked secret content: %v", err)
	}
}

func TestVertexQuotaProjectAlignment(t *testing.T) {
	dir := t.TempDir()
	saPath := writeSyntheticServiceAccount(t, dir, 0o400)
	adcJSON := `{"type":"authorized_user","client_id":"synthetic-client","client_secret":"synthetic-secret","refresh_token":"synthetic-refresh","quota_project_id":"unrelated-adc-project"}`
	adcPath := writeSecretFile(t, dir, "adc.json", adcJSON, 0o600)

	// Service account credentials have an empty quota project and must stay empty.
	unsetEnv(t, "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_QUOTA_PROJECT")
	ccSA, err := (Config{Provider: ProviderVertex, Project: "demo-project", Location: "global", CredentialsFile: saPath}).clientConfig()
	if err != nil {
		t.Fatalf("clientConfig(SA) error = %v", err)
	}
	if got, err := ccSA.Credentials.QuotaProjectID(context.Background()); err != nil || got != "" {
		t.Fatalf("SA QuotaProjectID = %q, %v; want empty", got, err)
	}

	// Authorized-user ADC carrying a default quota_project_id aligns with Config.Project.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	ccADC, err := (Config{Provider: ProviderVertex, Project: "demo-project", Location: "global"}).clientConfig()
	if err != nil {
		t.Fatalf("clientConfig(ADC) error = %v", err)
	}
	if got, err := ccADC.Credentials.QuotaProjectID(context.Background()); err != nil || got != "demo-project" {
		t.Fatalf("ADC QuotaProjectID = %q, %v; want demo-project", got, err)
	}

	// Explicit GOOGLE_CLOUD_QUOTA_PROJECT is preserved untouched.
	t.Setenv("GOOGLE_CLOUD_QUOTA_PROJECT", "explicit-quota-project")
	ccExplicit, err := (Config{Provider: ProviderVertex, Project: "demo-project", Location: "global"}).clientConfig()
	if err != nil {
		t.Fatalf("clientConfig(ADC explicit quota) error = %v", err)
	}
	if got, err := ccExplicit.Credentials.QuotaProjectID(context.Background()); err != nil || got != "explicit-quota-project" {
		t.Fatalf("ADC explicit QuotaProjectID = %q, %v; want explicit-quota-project", got, err)
	}

	// Missing ADC returns an error deterministically without probing metadata.
	unsetEnv(t, "GOOGLE_CLOUD_QUOTA_PROJECT")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(dir, "missing-adc.json"))
	if _, err := (Config{Provider: ProviderVertex, Project: "demo-project", Location: "global"}).clientConfig(); err == nil {
		t.Fatal("clientConfig(missing ADC) succeeded, want error")
	}
}

func TestListReturnsValidGenerateContentModelsSorted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"models":[
			{"name":"models/gemini-3.1-pro-preview","displayName":"Gemini 3.1 Pro Preview","supportedGenerationMethods":["generateContent"]},
			{"name":"publishers/google/models/gemini-3.5-flash","displayName":"Gemini 3.5 Flash","supportedGenerationMethods":["generateContent"]},
			{"name":"models/text-embedding-004","displayName":"Embedding","supportedGenerationMethods":["embedContent"]},
			{"name":"models/../bad-traversal","displayName":"Bad","supportedGenerationMethods":["generateContent"]}
		]}`)
	}))
	t.Cleanup(srv.Close)

	unsetEnv(t, "GOOGLE_GENAI_API_VERSION", "GOOGLE_API_KEY")
	t.Setenv("GEMINI_API_KEY", "synthetic-list-key")
	t.Setenv("GOOGLE_GEMINI_BASE_URL", srv.URL)

	got, err := List(context.Background(), Config{Provider: ProviderGemini})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(got) != 2 || got[0].ID != "gemini-3.1-pro-preview" || got[0].Label != "Gemini 3.1 Pro Preview" || got[1].ID != "gemini-3.5-flash" {
		t.Fatalf("List() = %+v", got)
	}
	if _, err := List(context.Background(), Config{Provider: "unknown"}); err == nil {
		t.Fatal("List(unknown provider) succeeded, want error")
	}
}

func TestSecretFilesExpandsHomeAndOmitsEmpty(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := Config{
		Provider:        ProviderVertex,
		APIKeyFile:      "~/keys/gemini.key",
		CredentialsFile: "/var/secrets/sa.json",
		MCPConfigFile:   "~/keys/adk-mcp.json",
	}
	got := cfg.SecretFiles()
	want := []string{
		filepath.Join(home, "keys", "gemini.key"),
		"/var/secrets/sa.json",
		filepath.Join(home, "keys", "adk-mcp.json"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("SecretFiles() = %v, want %v", got, want)
	}
	if empty := (Config{Provider: ProviderGemini}).SecretFiles(); len(empty) != 0 {
		t.Fatalf("SecretFiles(empty) = %v, want empty", empty)
	}
}

func TestCheckAuthCoversGeminiAndVertexPaths(t *testing.T) {
	dir := t.TempDir()
	keyFile := writeSecretFile(t, dir, "gemini.key", "synthetic-check-auth-key\n", 0o400)
	saFile := writeSyntheticServiceAccount(t, dir, 0o400)
	badSA := writeSecretFile(t, dir, "bad-sa.json", `{"bad":"json"}`, 0o600)

	unsetEnv(t, "GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "GCE_METADATA_HOST", "CLOUDSDK_CONFIG", "XDG_CONFIG_HOME")
	t.Setenv("HOME", dir)

	// Gemini: missing key fails, then file, GOOGLE_API_KEY, and GEMINI_API_KEY succeed.
	if _, err := (Config{Provider: ProviderGemini}).CheckAuth(); err == nil {
		t.Fatal("CheckAuth(gemini without key) = nil, want error")
	}
	if src, err := (Config{Provider: ProviderGemini, APIKeyFile: keyFile}).CheckAuth(); err != nil || src != "api_key_file" {
		t.Fatalf("CheckAuth(api_key_file) = %q, %v", src, err)
	}
	t.Setenv("GOOGLE_API_KEY", "synthetic-google-key")
	if src, err := (Config{Provider: ProviderGemini}).CheckAuth(); err != nil || src != "GOOGLE_API_KEY" {
		t.Fatalf("CheckAuth(GOOGLE_API_KEY) = %q, %v", src, err)
	}
	t.Setenv("GEMINI_API_KEY", "synthetic-gemini-key")
	if src, err := (Config{Provider: ProviderGemini}).CheckAuth(); err != nil || src != "GEMINI_API_KEY" {
		t.Fatalf("CheckAuth(GEMINI_API_KEY) = %q, %v", src, err)
	}

	// Vertex: private SA file succeeds, corrupt SA fails, missing ADC fails, ADC via env succeeds.
	if src, err := (Config{Provider: ProviderVertex, Project: "demo", Location: "us-central1", CredentialsFile: saFile}).CheckAuth(); err != nil || src != "credentials_file" {
		t.Fatalf("CheckAuth(vertex SA file) = %q, %v", src, err)
	}
	if _, err := (Config{Provider: ProviderVertex, Project: "demo", Location: "us-central1", CredentialsFile: badSA}).CheckAuth(); err == nil {
		t.Fatal("CheckAuth(vertex corrupt SA) = nil, want error")
	}
	if _, err := (Config{Provider: ProviderVertex, Project: "demo", Location: "us-central1"}).CheckAuth(); err == nil {
		t.Fatal("CheckAuth(vertex without ADC) = nil, want error")
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", saFile)
	if src, err := (Config{Provider: ProviderVertex, Project: "demo", Location: "us-central1"}).CheckAuth(); err != nil || src != "ADC" {
		t.Fatalf("CheckAuth(vertex ADC) = %q, %v", src, err)
	}
	if _, err := (Config{Provider: "unknown"}).CheckAuth(); err == nil {
		t.Fatal("CheckAuth(unknown provider) = nil, want error")
	}
}
