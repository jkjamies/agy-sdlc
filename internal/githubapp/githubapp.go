// Package githubapp talks to GitHub's REST and GraphQL APIs as the person
// logged in through the framework's App, with the token githubauth keeps.
// The App never acts as itself: it has no key here, and mints no tokens.
package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Client calls the REST and GraphQL APIs with one Authorization header.
type Client struct {
	Auth string // "Bearer <token>"
	API  string
	HTTP *http.Client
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

// login is a GitHub login: letters, digits and hyphens, then, for an
// enterprise's managed user, an underscore and the enterprise's short code,
// as in octocat_acme. It is looser than GitHub's rules for a new name, which
// allow no doubled hyphen, on purpose: refusing a real login would stop its
// owner, while a wrong one only fails to match the login GitHub reports.
var login = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*(?:_[A-Za-z0-9]+)?$`)

// IsLogin reports whether s can be a user's or an organization's login on
// GitHub, which is at most 39 characters long.
func IsLogin(s string) bool { return len(s) <= 39 && login.MatchString(s) }
