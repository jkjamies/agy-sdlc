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
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// API is the GitHub REST call surface used by GitHub adapters and publishers,
// so tests can replace it.
type API interface {
	Do(ctx context.Context, method, path string, body, out any) error
}

// Account is a GitHub account a commit names: the owner, or the App's bot
// user.
type Account struct {
	Login string // such as "jkjamies", or "agy-sdlc[bot]" for the App's bot
	ID    int64
}

// Email is GitHub's noreply address for the account, which links a commit
// to it without showing anyone's own address.
func (a Account) Email() string { return fmt.Sprintf("%d+%s@users.noreply.github.com", a.ID, a.Login) }

// BotFor finds the bot account of the App the client's login came through. A
// user's token lists only that App's installations, so the first names it.
func BotFor(ctx context.Context, api API) (Account, error) {
	var inst struct {
		Installations []struct {
			AppSlug string `json:"app_slug"`
		} `json:"installations"`
	}
	if err := api.Do(ctx, http.MethodGet, "/user/installations?per_page=1", nil, &inst); err != nil {
		return Account{}, fmt.Errorf("find the App's installation: %w", err)
	}
	if len(inst.Installations) == 0 || inst.Installations[0].AppSlug == "" {
		return Account{}, errors.New("the App isn't installed anywhere this login can see")
	}
	login := inst.Installations[0].AppSlug + "[bot]"
	var user struct {
		ID int64 `json:"id"`
	}
	if err := api.Do(ctx, http.MethodGet, "/users/"+url.PathEscape(login), nil, &user); err != nil {
		return Account{}, fmt.Errorf("read the App's bot account: %w", err)
	}
	return Account{Login: login, ID: user.ID}, nil
}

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

// HTTPStatus returns the HTTP status code of the API response.
func (e *Error) HTTPStatus() int { return e.Status }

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

// Do sends a JSON request with the default GitHub Accept header and decodes a
// JSON response into out, if non-nil.
func (c Client) Do(ctx context.Context, method, path string, body, out any) error {
	return c.DoAccept(ctx, method, path, "application/vnd.github+json", body, out)
}

// DoAccept sends a JSON request with an explicit GitHub Accept media type
// (defaulting empty to application/vnd.github+json) and decodes a JSON response
// into out, if non-nil.
func (c Client) DoAccept(ctx context.Context, method, path, accept string, body, out any) error {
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
	if strings.TrimSpace(accept) == "" {
		accept = "application/vnd.github+json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", c.Auth)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := secureClient(c.HTTP)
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

const (
	defaultJobLogTail   = 64 << 10
	maxJobLogDownload   = 8 << 20
	jobLogScanLookahead = 4 << 10
)

var repoSegment = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && repoSegment.MatchString(s)
}

// Download streams a GitHub file or attachment from rawURL into dst up to
// maxBytes, sending Authorization only to the initial GitHub origin and
// stripping Authorization and Cookie headers across cross-origin redirects
// while refusing non-HTTPS redirects (except loopback HTTP in tests). Returned
// errors strip URL query strings and omit raw nested redirect errors so
// pre-signed CDN parameters never leak.
func (c Client) Download(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return 0, errors.New("invalid GitHub download URL")
	}
	cleanURL := sanitizeURL(u)
	api := c.API
	if api == "" {
		api = "https://api.github.com"
	}
	apiURL, err := url.Parse(api)
	if err != nil {
		return 0, errors.New("invalid GitHub API URL")
	}
	apiLoopback := isLoopbackHost(apiURL.Hostname())
	if !strings.EqualFold(u.Scheme, "https") && !(strings.EqualFold(u.Scheme, "http") && apiLoopback && isLoopbackHost(u.Hostname())) {
		return 0, fmt.Errorf("refusing non-https GitHub download scheme %s", u.Scheme)
	}
	if maxBytes <= 0 {
		maxBytes = 50 << 20
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, fmt.Errorf("download GitHub attachment %s: build request failed", cleanURL)
	}
	if c.Auth != "" && isGitHubAuthHost(u, apiURL) {
		req.Header.Set("Authorization", c.Auth)
	}
	hc := downloadClient(c.HTTP, apiLoopback)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, downloadError(cleanURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, &Error{Status: resp.StatusCode, Body: resp.Status}
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return n, fmt.Errorf("download GitHub attachment %s: read failed", cleanURL)
	}
	if n > maxBytes {
		return n, fmt.Errorf("GitHub attachment exceeds %d bytes", maxBytes)
	}
	return n, nil
}

type downloadRedirectError struct {
	msg string
}

func (e downloadRedirectError) Error() string { return e.msg }

func sanitizeURL(u *url.URL) string {
	cp := *u
	cp.User = nil
	cp.RawQuery = ""
	cp.Fragment = ""
	return cp.String()
}

func downloadError(cleanURL string, err error) error {
	op := "request"
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Op != "" {
			op = ue.Op
		}
		var redirErr downloadRedirectError
		if errors.As(ue.Err, &redirErr) {
			return fmt.Errorf("download GitHub attachment %s: %s failed: %s", cleanURL, op, redirErr.msg)
		}
	}
	return fmt.Errorf("download GitHub attachment %s: %s failed", cleanURL, op)
}

func isGitHubAuthHost(u, apiURL *url.URL) bool {
	h := strings.ToLower(u.Hostname())
	if h == "github.com" || h == "api.github.com" {
		return true
	}
	return apiURL != nil && strings.EqualFold(h, apiURL.Hostname())
}

func downloadClient(base *http.Client, allowLoopbackHTTP bool) *http.Client {
	hc := &http.Client{Timeout: 2 * time.Minute}
	var prev func(*http.Request, []*http.Request) error
	if base != nil {
		*hc = *base
		if hc.Timeout <= 0 {
			hc.Timeout = 2 * time.Minute
		}
		prev = base.CheckRedirect
	}
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return downloadRedirectError{msg: fmt.Sprintf("GitHub download redirected %d times", len(via))}
		}
		if len(via) > 0 && !sameOrigin(via[0].URL, req.URL) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			if !strings.EqualFold(req.URL.Scheme, "https") && !(allowLoopbackHTTP && strings.EqualFold(req.URL.Scheme, "http") && isLoopbackHost(req.URL.Hostname())) {
				return downloadRedirectError{msg: fmt.Sprintf("GitHub download redirected to non-https scheme %s", req.URL.Scheme)}
			}
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
	return hc
}

// JobLogTail fetches the bounded trailing lines of a GitHub Actions job log,
// validating owner, repo, and jobID, stripping Authorization across
// cross-origin redirects, restricting redirects to GitHub and Azure Actions
// blob storage hosts, capping kept bytes (with bounded scan lookahead past the
// cut and withholding any incomplete trailing line when truncated), and
// scrubbing credentials before returning at most maxBytes of whole-line UTF-8
// tail (defaulting to 64 KiB).
func (c Client) JobLogTail(ctx context.Context, owner, repo string, jobID int64, maxBytes int) (string, error) {
	if !validSegment(owner) {
		return "", fmt.Errorf("invalid GitHub owner %q", owner)
	}
	if !validSegment(repo) {
		return "", fmt.Errorf("invalid GitHub repo %q", repo)
	}
	if jobID <= 0 {
		return "", fmt.Errorf("invalid GitHub Actions job ID %d", jobID)
	}
	if maxBytes <= 0 {
		maxBytes = defaultJobLogTail
	}
	api := c.API
	if api == "" {
		api = "https://api.github.com"
	}
	apiURL, err := url.Parse(api)
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/actions/jobs/%d/logs", strings.TrimSuffix(api, "/"), owner, repo, jobID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if c.Auth != "" {
		req.Header.Set("Authorization", c.Auth)
	}
	hc := jobLogClient(c.HTTP, apiURL)
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return "", &Error{Status: resp.StatusCode, Body: truncate(string(b), 500)}
	}
	return readJobLogTail(resp.Body, maxJobLogDownload, maxBytes)
}

func jobLogClient(base *http.Client, apiURL *url.URL) *http.Client {
	hc := &http.Client{Timeout: 60 * time.Second}
	var prev func(*http.Request, []*http.Request) error
	if base != nil {
		*hc = *base
		if hc.Timeout <= 0 {
			hc.Timeout = 60 * time.Second
		}
		prev = base.CheckRedirect
	}
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !allowedJobLogRedirect(req.URL, apiURL) {
			return fmt.Errorf("refusing job log redirect to %s://%s", req.URL.Scheme, req.URL.Host)
		}
		if len(via) > 0 && !sameOrigin(via[0].URL, req.URL) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
		}
		if prev != nil {
			return prev(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return hc
}

func allowedJobLogRedirect(target, apiURL *url.URL) bool {
	if target == nil || target.Host == "" {
		return false
	}
	h := strings.ToLower(target.Hostname())
	apiLoopback := apiURL != nil && isLoopbackHost(apiURL.Hostname())
	if strings.EqualFold(target.Scheme, "http") {
		return apiLoopback && isLoopbackHost(h)
	}
	if !strings.EqualFold(target.Scheme, "https") {
		return false
	}
	if apiURL != nil && strings.EqualFold(target.Hostname(), apiURL.Hostname()) {
		return true
	}
	if apiLoopback && isLoopbackHost(h) {
		return true
	}
	return h == "github.com" || strings.HasSuffix(h, ".github.com") || h == "githubusercontent.com" || strings.HasSuffix(h, ".githubusercontent.com") || strings.HasSuffix(h, ".blob.core.windows.net")
}

func isLoopbackHost(h string) bool {
	return strings.EqualFold(h, "localhost") || net.ParseIP(h).IsLoopback()
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(canonicalHostPort(a), canonicalHostPort(b))
}

func canonicalHostPort(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func readJobLogTail(r io.Reader, downloadLimit int64, tailBytes int) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, downloadLimit+jobLogScanLookahead))
	if err != nil {
		return "", err
	}
	if rules := secretscan.Found(string(b)); len(rules) > 0 {
		return fmt.Sprintf("[credential withheld: %s]", strings.Join(rules, ", ")), nil
	}
	over := int64(len(b)) > downloadLimit
	if over {
		b = b[:downloadLimit]
		if nl := bytes.LastIndexByte(b, '\n'); nl >= 0 {
			b = b[:nl]
		} else {
			b = nil
		}
	}
	tail := tailLines(string(b), tailBytes)
	if over && tail != "" {
		const note = "[job log truncated at download limit]\n"
		if len(note) < tailBytes {
			tail = note + tailLines(tail, tailBytes-len(note))
		}
	}
	return tail, nil
}

func tailLines(s string, limit int) string {
	s = strings.TrimSpace(s)
	if limit <= 0 || len(s) <= limit {
		return s
	}
	start := len(s) - limit
	b := s[start:]
	if s[start-1] != '\n' {
		if nl := strings.IndexByte(b, '\n'); nl >= 0 && nl+1 < len(b) {
			return b[nl+1:]
		}
	}
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return b
}

// secureClient returns an HTTP client that refuses redirects to non-https
// non-loopback targets, so an Authorization header never crosses a network in
// the clear, while keeping any Transport, Timeout, Jar, and CheckRedirect on base.
func secureClient(base *http.Client) *http.Client {
	hc := &http.Client{Timeout: 60 * time.Second}
	var prev func(*http.Request, []*http.Request) error
	if base != nil {
		*hc = *base
		if hc.Timeout <= 0 {
			hc.Timeout = 60 * time.Second
		}
		prev = base.CheckRedirect
	}
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !allowedRedirectURL(req.URL) {
			return fmt.Errorf("refusing redirect to non-https target %s://%s", req.URL.Scheme, req.URL.Host)
		}
		if prev != nil {
			return prev(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return hc
}

func allowedRedirectURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	if strings.EqualFold(u.Scheme, "https") {
		return true
	}
	h := u.Hostname()
	return strings.EqualFold(u.Scheme, "http") && (h == "localhost" || net.ParseIP(h).IsLoopback())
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
