// Package githubapp authenticates as a GitHub App and talks to the GitHub API
// with short-lived installation tokens. Every token is scoped to one repo and
// to the permissions the caller names, so nothing holds more than it needs.
package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

// App is a GitHub App identity.
type App struct {
	ClientID string // the recommended JWT issuer
	Key      *rsa.PrivateKey
	API      string // defaults to https://api.github.com
	HTTP     *http.Client
	Now      func() time.Time
}

// LoadKey reads a PEM private key as GitHub issues it (PKCS#1), or PKCS#8.
func LoadKey(path string) (*rsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("no PEM block in " + path)
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not RSA")
	}
	return rk, nil
}

// JWT returns a token that authenticates as the App itself. GitHub accepts a
// lifetime of at most 10 minutes; iat is backdated for clock drift.
func (a App) JWT() (string, error) {
	now := a.now()
	header := map[string]string{"alg": "RS256", "typ": "JWT"}
	claims := map[string]any{"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": a.ClientID}
	hb, _ := json.Marshal(header)
	cb, _ := json.Marshal(claims)
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString(hb) + "." + enc.EncodeToString(cb)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// Token is an installation access token. It expires within an hour.
type Token struct {
	Value     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// InstallationToken returns a token for owner/repo, limited to that repo and
// to perms, for example {"contents": "write", "pull_requests": "write"}.
func (a App) InstallationToken(ctx context.Context, owner, repo string, perms map[string]string) (Token, error) {
	jwt, err := a.JWT()
	if err != nil {
		return Token{}, err
	}
	asApp := Client{Auth: "Bearer " + jwt, API: a.API, HTTP: a.HTTP}
	var inst struct {
		ID int64 `json:"id"`
	}
	if err := asApp.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/installation", owner, repo), nil, &inst); err != nil {
		return Token{}, fmt.Errorf("find the App's installation on %s/%s: %w", owner, repo, err)
	}
	var tok Token
	body := map[string]any{"repositories": []string{repo}, "permissions": perms}
	if err := asApp.Do(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", inst.ID), body, &tok); err != nil {
		return Token{}, fmt.Errorf("create an installation token: %w", err)
	}
	if tok.Value == "" {
		return Token{}, errors.New("GitHub returned an empty installation token")
	}
	return tok, nil
}

func (a App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// Client calls the REST and GraphQL APIs with one Authorization header.
type Client struct {
	Auth string // "Bearer <jwt>" or "token <installation token>"
	API  string
	HTTP *http.Client
}

// ForToken returns a client that acts with an installation token.
func ForToken(t Token, api string, hc *http.Client) Client {
	return Client{Auth: "token " + t.Value, API: api, HTTP: hc}
}

// Error is a non-2xx API response.
type Error struct {
	Status int
	Body   string
}

func (e *Error) Error() string { return fmt.Sprintf("GitHub API %d: %s", e.Status, e.Body) }

// Do sends a JSON request and decodes a JSON response into out, if non-nil.
func (c Client) Do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	api := c.API
	if api == "" {
		api = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(api, "/")+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", c.Auth)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return &Error{Status: resp.StatusCode, Body: truncate(string(b), 500)}
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// GraphQL runs a query and decodes its data into out. GraphQL reports errors
// in the body with a 200, so those are returned as errors too.
func (c Client) GraphQL(ctx context.Context, query string, vars map[string]any, out any) error {
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.Do(ctx, http.MethodPost, "/graphql", map[string]any{"query": query, "variables": vars}, &resp); err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		return fmt.Errorf("GraphQL: %s", resp.Errors[0].Message)
	}
	return json.Unmarshal(resp.Data, out)
}

// truncate shortens s to at most n bytes, on a character boundary.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
