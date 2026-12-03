package adk

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/agent/models"
	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
)

func writeSyntheticSA(t *testing.T, dir string, mode os.FileMode) string {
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
	raw, err := json.Marshal(map[string]any{
		"type":         "service_account",
		"project_id":   "demo-proj",
		"private_key":  string(pemBlock),
		"client_email": "worker@demo-proj.iam.gserviceaccount.com",
		"token_uri":    "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "sa.json")
	if err := os.WriteFile(p, raw, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDoctorChecksGeminiAndVertex(t *testing.T) {
	dir := t.TempDir()
	key0400 := filepath.Join(dir, "gemini-0400.key")
	key0644 := filepath.Join(dir, "gemini-0644.key")
	for p, mode := range map[string]os.FileMode{key0400: 0o400, key0644: 0o644} {
		if err := os.WriteFile(p, []byte("synthetic-key-value\n"), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	sa0400 := writeSyntheticSA(t, dir, 0o400)

	t.Setenv("HOME", dir)
	for _, k := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "GCE_METADATA_HOST", "CLOUDSDK_CONFIG", "XDG_CONFIG_HOME"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}

	// Bad provider or permissive key file fails config check.
	if got := DoctorChecks(models.Config{Provider: "ollama"}, "/cfg.json"); len(got) != 1 || got[0].Status != agentrt.CheckFail {
		t.Fatalf("DoctorChecks(ollama) = %+v", got)
	}
	if got := DoctorChecks(models.Config{Provider: models.ProviderGemini, APIKeyFile: key0644}, "/cfg.json"); len(got) != 1 || got[0].Status != agentrt.CheckFail {
		t.Fatalf("DoctorChecks(0644 key) = %+v", got)
	}

	// Gemini with missing env/file fails auth check.
	if got := DoctorChecks(models.Config{Provider: models.ProviderGemini}, "/cfg.json"); len(got) != 2 || got[0].Status != agentrt.CheckOK || got[1].Status != agentrt.CheckFail {
		t.Fatalf("DoctorChecks(gemini no key) = %+v", got)
	}

	// Gemini with 0400 key file passes both checks without leaking key content.
	got := DoctorChecks(models.Config{Provider: models.ProviderGemini, APIKeyFile: key0400}, "/cfg.json")
	if len(got) != 2 || got[0].Status != agentrt.CheckOK || got[1].Status != agentrt.CheckOK || strings.Contains(got[1].Detail, "synthetic-key-value") {
		t.Fatalf("DoctorChecks(gemini 0400) = %+v", got)
	}

	// Vertex missing project/location fails config check.
	if got := DoctorChecks(models.Config{Provider: models.ProviderVertex, Project: "demo"}, "/cfg.json"); len(got) != 1 || got[0].Status != agentrt.CheckFail {
		t.Fatalf("DoctorChecks(vertex no location) = %+v", got)
	}

	// Vertex with valid 0400 credentials_file passes both checks.
	vSA := DoctorChecks(models.Config{Provider: models.ProviderVertex, Project: "demo-proj", Location: "us-central1", CredentialsFile: sa0400}, "/cfg.json")
	if len(vSA) != 2 || vSA[0].Status != agentrt.CheckOK || vSA[1].Status != agentrt.CheckOK || !strings.Contains(vSA[1].Detail, "credentials_file") {
		t.Fatalf("DoctorChecks(vertex SA) = %+v", vSA)
	}

	// Vertex without ADC fails auth check, and passes when ADC is available.
	vNoADC := DoctorChecks(models.Config{Provider: models.ProviderVertex, Project: "demo-proj", Location: "us-central1"}, "/cfg.json")
	if len(vNoADC) != 2 || vNoADC[0].Status != agentrt.CheckOK || vNoADC[1].Status != agentrt.CheckFail || !strings.Contains(vNoADC[1].Fix, "application-default") {
		t.Fatalf("DoctorChecks(vertex no ADC) = %+v", vNoADC)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", sa0400)
	vADC := DoctorChecks(models.Config{Provider: models.ProviderVertex, Project: "demo-proj", Location: "us-central1"}, "/cfg.json")
	if len(vADC) != 2 || vADC[0].Status != agentrt.CheckOK || vADC[1].Status != agentrt.CheckOK || !strings.Contains(vADC[1].Detail, "ADC") {
		t.Fatalf("DoctorChecks(vertex ADC) = %+v", vADC)
	}
}
