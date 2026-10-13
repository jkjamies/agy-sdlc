package githubapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testApp(t *testing.T) (App, *rsa.PublicKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	return App{ClientID: "Iv1.test", Key: key, Now: func() time.Time { return now }}, &key.PublicKey
}

// verify checks a JWT's RS256 signature and returns its claims.
func verify(t *testing.T, jwt string, pub *rsa.PublicKey) map[string]any {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT has %d parts", len(parts))
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatalf("signature does not verify: %v", err)
	}
	var header map[string]string
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if err := json.Unmarshal(hb, &header); err != nil || header["alg"] != "RS256" {
		t.Fatalf("header = %s", hb)
	}
	var claims map[string]any
	cb, _ := base64.RawURLEncoding.DecodeString(parts[1])
	if err := json.Unmarshal(cb, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestJWT(t *testing.T) {
	app, pub := testApp(t)
	jwt, err := app.JWT()
	if err != nil {
		t.Fatal(err)
	}
	c := verify(t, jwt, pub)
	iat, exp := int64(c["iat"].(float64)), int64(c["exp"].(float64))
	if c["iss"] != "Iv1.test" || iat != 1_800_000_000-60 || exp-iat > 600 {
		t.Fatalf("claims = %v; iss must be the client ID, iat backdated, and the lifetime at most 10 minutes", c)
	}
}

func TestInstallationTokenIsScoped(t *testing.T) {
	app, pub := testApp(t)
	var asked map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			t.Errorf("%s %s: authorization %q", r.Method, r.URL.Path, auth)
		}
		verify(t, strings.TrimPrefix(auth, "Bearer "), pub)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/jkjamies/KodalityWasm/installation":
			_, _ = w.Write([]byte(`{"id":42}`))
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
			_ = json.NewDecoder(r.Body).Decode(&asked)
			_, _ = w.Write([]byte(`{"token":"ghs_test","expires_at":"2027-01-15T08:00:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	app.API = srv.URL

	tok, err := app.InstallationToken(context.Background(), "jkjamies", "KodalityWasm", map[string]string{"contents": "write"})
	if err != nil {
		t.Fatal(err)
	}
	if tok.Value != "ghs_test" {
		t.Fatalf("token = %+v", tok)
	}
	repos, _ := asked["repositories"].([]any)
	perms, _ := asked["permissions"].(map[string]any)
	if len(repos) != 1 || repos[0] != "KodalityWasm" || perms["contents"] != "write" || len(perms) != 1 {
		t.Fatalf("token request = %v; it must name one repo and only the permissions asked for", asked)
	}
}

func TestGraphQLErrorsAreErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"Could not resolve to a PullRequest"}]}`))
	}))
	defer srv.Close()
	var out any
	err := Client{Auth: "token x", API: srv.URL}.GraphQL(context.Background(), "query{}", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "Could not resolve") {
		t.Fatalf("err = %v", err)
	}
}
