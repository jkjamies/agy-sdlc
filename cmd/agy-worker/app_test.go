package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGithubRepo(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:jkjamies/KodalityWasm.git":       "jkjamies/KodalityWasm",
		"https://github.com/jkjamies/agy-sdlc":           "jkjamies/agy-sdlc",
		"https://github.com/jkjamies/agy-sdlc.git":       "jkjamies/agy-sdlc",
		"ssh://git@github.com/jkjamies/Omnivore.git":     "jkjamies/Omnivore",
		"https://github.com.evil.example/jkjamies/x.git": "",
		"git@gitlab.com:jkjamies/x.git":                  "",
		"https://github.com/jkjamies/x/../../y":          "",
		"https://github.com/../x":                        "",
	} {
		owner, repo, err := githubRepo(url)
		got := owner + "/" + repo
		if err != nil {
			got = ""
		}
		if got != want {
			t.Errorf("githubRepo(%q) = %q, want %q", url, got, want)
		}
	}
}

func writeConfig(t *testing.T, keyMode os.FileMode, body string) string {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "app.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(keyPath, pemBytes, keyMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, keyMode); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "github-app.json")
	body = strings.ReplaceAll(body, "KEY", keyPath)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAppConfig(t *testing.T) {
	path := writeConfig(t, 0o600, `{"client_id":"Iv23test","private_key":"KEY","owner":"jkjamies","review_bots":["coderabbitai[bot]"]}`)
	c, err := loadAppConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxRounds != 3 || c.CapLabel != "needs-human" {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if _, err := c.app(); err != nil {
		t.Fatalf("app(): %v", err)
	}
}

func TestAppConfigRefusesAnExposedKey(t *testing.T) {
	path := writeConfig(t, 0o644, `{"client_id":"Iv23test","private_key":"KEY","owner":"jkjamies"}`)
	c, err := loadAppConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.app(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("app() = %v; a key other users can read must be refused", err)
	}
}

func TestAppConfigNeedsTheEssentials(t *testing.T) {
	path := writeConfig(t, 0o600, `{"client_id":"Iv23test","private_key":"KEY"}`)
	if _, err := loadAppConfig(path); err == nil {
		t.Fatal("a config without an owner must be refused")
	}
}
