package app

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitHubRepo(t *testing.T) {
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
		owner, repo, err := GitHubRepo(url)
		got := owner + "/" + repo
		if err != nil {
			got = ""
		}
		if got != want {
			t.Errorf("GitHubRepo(%q) = %q, want %q", url, got, want)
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
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.MaxRounds != 3 || c.CapLabel != "needs-human" {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if _, err := c.App(); err != nil {
		t.Fatalf("App(): %v", err)
	}
}

func TestAppConfigRefusesAnExposedKey(t *testing.T) {
	path := writeConfig(t, 0o644, `{"client_id":"Iv23test","private_key":"KEY","owner":"jkjamies"}`)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.App(); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("App() = %v; a key other users can read must be refused", err)
	}
}

func TestAppConfigNeedsTheEssentials(t *testing.T) {
	path := writeConfig(t, 0o600, `{"client_id":"Iv23test","private_key":"KEY"}`)
	if _, err := Load(path); err == nil {
		t.Fatal("a config without an owner must be refused")
	}
}

func TestTheKeyGuardLooksWhereItIsTold(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	key := filepath.Join(t.TempDir(), "owner.pem")
	if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadableKey(filepath.Join(t.TempDir(), "missing.json"), key); !ok || got != key {
		t.Fatalf("ReadableKey() = %q, %v; a key it is told of and can read must be found", got, ok)
	}
	if _, ok := ReadableKey(filepath.Join(t.TempDir(), "missing.json"), filepath.Join(t.TempDir(), "absent.pem")); ok {
		t.Fatal("a key that isn't there was found")
	}
}

func TestATildeInTheConfigIsItsOwnersHome(t *testing.T) {
	// HOME says one thing; the config's owner, this user, has another home
	// in the user database. The key path follows the owner.
	t.Setenv("HOME", t.TempDir())
	cfg := filepath.Join(t.TempDir(), "github-app.json")
	if err := os.WriteFile(cfg, []byte(`{"private_key":"~/.agy-sdlc/secrets/github-app.pem"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if got := ownerHome(cfg); got != me.HomeDir {
		t.Fatalf("ownerHome() = %q, want the owner's home %q, not $HOME", got, me.HomeDir)
	}
	if got := expandFor("~/a/b.pem", "/Users/owner"); got != "/Users/owner/a/b.pem" {
		t.Fatalf("expandFor() = %q", got)
	}
	if got := expandFor("/abs/b.pem", "/Users/owner"); got != "/abs/b.pem" {
		t.Fatalf("expandFor() = %q", got)
	}
}

func TestALoginSendsNothingInTheClear(t *testing.T) {
	dir := t.TempDir()
	write := func(cfg string) string {
		p := filepath.Join(dir, "github-app.json")
		if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, cfg := range []string{
		`{"client_id": "Iv23li"}`,
		`{"client_id": "Iv23li", "web": "https://github.com", "api": "https://api.github.com"}`,
		`{"client_id": "Iv23li", "web": "http://127.0.0.1:8080", "api": "http://localhost:8080"}`,
	} {
		if _, err := LoginApp(write(cfg)); err != nil {
			t.Errorf("LoginApp(%s) = %v", cfg, err)
		}
	}
	for _, cfg := range []string{
		`{"client_id": "Iv23li", "web": "http://github.example.com"}`,
		`{"client_id": "Iv23li", "api": "http://10.0.0.5"}`,
		`{"client_id": "Iv23li", "web": "github.com"}`,
		`{"web": "https://github.com"}`,
	} {
		if _, err := LoginApp(write(cfg)); err == nil {
			t.Errorf("LoginApp(%s) accepted it", cfg)
		}
	}
}
