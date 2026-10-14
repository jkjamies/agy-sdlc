package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/githubauth"
)

// loginServer plays GitHub for a login that's approved at the first poll.
func loginServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { json.NewEncoder(w).Encode(v) }
		switch r.URL.Path {
		case "/login/device/code":
			reply(map[string]any{"device_code": "dev", "user_code": "WDJB-MJHT",
				"verification_uri": "https://github.com/login/device", "expires_in": 900, "interval": 1})
		case "/login/oauth/access_token":
			reply(map[string]any{"access_token": "ghu_test", "expires_in": 28800,
				"refresh_token": "ghr_test", "refresh_token_expires_in": 15897600})
		case "/user":
			reply(map[string]any{"login": "jkjamies", "id": 69278911})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestLoginKeepsTheLoginWhereOnlyTheOwnerCanReadIt(t *testing.T) {
	srv := loginServer(t)
	dir := t.TempDir()
	// An App config with no private key: logging in needs the client ID alone.
	appPath := filepath.Join(dir, "github-app.json")
	cfg := map[string]any{"client_id": "Iv23liTest", "owner": "jkjamies", "web": srv.URL, "api": srv.URL}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(appPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	loginPath := filepath.Join(dir, "secrets", "github-user.json")
	if code, err := loginCmd([]string{"--app", appPath, "--github-login", loginPath}); code != 0 || err != nil {
		t.Fatalf("login = %d, %v", code, err)
	}
	if info, err := os.Stat(loginPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("login file = %v, %v", info, err)
	}
	got, err := githubauth.Store{Path: loginPath}.Load()
	if err != nil || got.Login != "jkjamies" || got.Access != "ghu_test" {
		t.Fatalf("saved %v, %v", got, err)
	}
	if code, err := logoutCmd([]string{"--github-login", loginPath}); code != 0 || err != nil {
		t.Fatalf("logout = %d, %v", code, err)
	}
	if _, err := os.Stat(loginPath); !os.IsNotExist(err) {
		t.Fatalf("the login is still there after logout: %v", err)
	}
}
