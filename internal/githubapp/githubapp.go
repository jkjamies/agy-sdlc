// Package githubapp talks to GitHub's REST and GraphQL APIs as the person
// logged in through the framework's App, with the token githubauth keeps.
// The App never acts as itself: it has no key here, and mints no tokens.
package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

// GraphQLError is an error GraphQL reported in its answer's body, with its
// type where GitHub gives one, such as FORBIDDEN.
type GraphQLError struct {
	Type    string
	Message string
}

func (e *GraphQLError) Error() string { return "GraphQL: " + e.Message }

// Forbidden reports whether err is GitHub refusing what the token may not
// do, such as reading what the App has no permission for: a 403, or
// GraphQL's FORBIDDEN.
func Forbidden(err error) bool {
	var rest *Error
	var gql *GraphQLError
	return (errors.As(err, &rest) && rest.Status == http.StatusForbidden) || (errors.As(err, &gql) && gql.Type == "FORBIDDEN")
}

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
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.Do(ctx, http.MethodPost, "/graphql", map[string]any{"query": query, "variables": vars}, &resp); err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		return &GraphQLError{Type: resp.Errors[0].Type, Message: resp.Errors[0].Message}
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
