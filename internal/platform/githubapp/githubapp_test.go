package githubapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestGraphQLErrorsAreErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":null,"errors":[{"message":"Could not resolve to a PullRequest"}]}`))
	}))
	defer srv.Close()
	var out any
	err := Client{Auth: "token x", API: srv.URL}.GraphQL(context.Background(), "query{}", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "Could not resolve") || Forbidden(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestARefusalIsToldApartFromAFailure(t *testing.T) {
	for err, want := range map[error]bool{
		&GraphQLError{Type: "FORBIDDEN", Message: "Resource not accessible by integration"}: true,
		fmt.Errorf("checks: %w", &Error{Status: http.StatusForbidden}):                      true,
		&GraphQLError{Type: "NOT_FOUND"}:                                                    false,
		&Error{Status: http.StatusBadGateway}:                                               false,
		errors.New("connection reset"):                                                      false,
	} {
		if got := Forbidden(err); got != want {
			t.Errorf("Forbidden(%v) = %v", err, got)
		}
	}
}

func TestAnErrorSaysItsStatusAndAShortBody(t *testing.T) {
	err := &Error{Status: 404, Body: `{"message":"Not Found"}`}
	if got := err.Error(); got != `GitHub API 404: {"message":"Not Found"}` {
		t.Errorf("Error() = %q", got)
	}
	if err.HTTPStatus() != http.StatusNotFound {
		t.Errorf("HTTPStatus() = %d, want 404", err.HTTPStatus())
	}
	// A body is cut on a character's boundary, never inside one.
	if got := truncate("héllo", 2); got != "h…" {
		t.Errorf("truncate() = %q", got)
	}
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate() of a short body = %q", got)
	}
	if err := (Client{}).Do(context.Background(), "bad\n", "/x", map[string]int{"a": 1}, nil); err == nil {
		t.Error("Do(invalid method) succeeded")
	}
	if err := (Client{}).Do(context.Background(), http.MethodPost, "/x", make(chan int), nil); err == nil {
		t.Error("Do(unmarshalable body) succeeded")
	}

	var gotAccepts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccepts = append(gotAccepts, r.Header.Get("Accept"))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := Client{Auth: "Bearer tok", API: srv.URL}
	var res map[string]bool
	if err := c.DoAccept(context.Background(), http.MethodGet, "/test", "application/vnd.github.full+json", nil, &res); err != nil || !res["ok"] {
		t.Fatalf("DoAccept(full+json) = %v, %+v", err, res)
	}
	if err := c.DoAccept(context.Background(), http.MethodGet, "/test", "", nil, &res); err != nil {
		t.Fatalf("DoAccept(empty) = %v", err)
	}
	if len(gotAccepts) != 2 || gotAccepts[0] != "application/vnd.github.full+json" || gotAccepts[1] != "application/vnd.github+json" {
		t.Fatalf("Accept headers = %v", gotAccepts)
	}
}

func TestClientRefusesPlainHTTPDowngradeRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downgrade":
			http.Redirect(w, r, "http://evil.example/user", http.StatusFound)
		case "/loopback-hop":
			http.Redirect(w, r, "http://"+r.Host+"/ok", http.StatusFound)
		case "/ok":
			_, _ = w.Write([]byte(`{"login":"jkjamies"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := Client{Auth: "Bearer secret_tok", API: srv.URL}
	if err := c.Do(context.Background(), http.MethodGet, "/downgrade", nil, nil); err == nil || !strings.Contains(err.Error(), "non-https") {
		t.Fatalf("Do(downgrade redirect) = %v; want non-https redirect refusal", err)
	}
	var out struct {
		Login string `json:"login"`
	}
	if err := c.Do(context.Background(), http.MethodGet, "/loopback-hop", nil, &out); err != nil || out.Login != "jkjamies" {
		t.Fatalf("Do(loopback redirect) = %+v, %v; want loopback redirect allowed", out, err)
	}
	customCalled := false
	custom := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			customCalled = true
			return nil
		},
	}
	cCustom := Client{Auth: "Bearer secret_tok", API: srv.URL, HTTP: custom}
	if err := cCustom.Do(context.Background(), http.MethodGet, "/downgrade", nil, nil); err == nil || !strings.Contains(err.Error(), "non-https") || customCalled {
		t.Fatalf("Do(custom client downgrade) = %v, customCalled=%v; want non-https redirect refused first", err, customCalled)
	}
	if err := cCustom.Do(context.Background(), http.MethodGet, "/loopback-hop", nil, &out); err != nil || !customCalled {
		t.Fatalf("Do(custom client loopback) = %v, customCalled=%v; want custom CheckRedirect chained", err, customCalled)
	}
}

func TestJobLogTailStripsAuthEnforcesAllowlistCapsAndScrubs(t *testing.T) {
	// Input validation refuses invalid owners, repos, and job IDs.
	for _, tc := range []struct {
		name, owner, repo string
		jobID             int64
	}{
		{"empty owner", "", "r", 1},
		{"dotdot owner", "..", "r", 1},
		{"slash owner", "o/x", "r", 1},
		{"empty repo", "o", "", 1},
		{"dot repo", "o", ".", 1},
		{"zero job", "o", "r", 0},
		{"negative job", "o", "r", -5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := (Client{}).JobLogTail(context.Background(), tc.owner, tc.repo, tc.jobID, 0); err == nil {
				t.Fatalf("JobLogTail(%q, %q, %d) succeeded, want validation error", tc.owner, tc.repo, tc.jobID)
			}
		})
	}
	if _, err := (Client{API: "://bad"}).JobLogTail(context.Background(), "o", "r", 1, 0); err == nil {
		t.Fatal("JobLogTail(bad API URL) succeeded")
	}

	// Cross-origin redirect (different loopback port) strips Authorization and Cookie.
	var blobAuth, blobCookie string
	blobBody := "line1\nline2\nFAIL: TestFoo\nexit status 1\n"
	blobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		blobAuth = r.Header.Get("Authorization")
		blobCookie = r.Header.Get("Cookie")
		_, _ = w.Write([]byte(blobBody))
	}))
	defer blobSrv.Close()

	var redirectTarget string
	apiStatus := http.StatusFound
	var apiAuth string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/repos/o/r/actions/jobs/42/logs" {
			http.NotFound(w, r)
			return
		}
		if apiStatus != http.StatusFound {
			w.WriteHeader(apiStatus)
			_, _ = w.Write([]byte(`{"message":"denied"}`))
			return
		}
		http.Redirect(w, r, redirectTarget, http.StatusFound)
	}))
	defer apiSrv.Close()

	c := Client{Auth: "Bearer tok_value", API: apiSrv.URL}
	redirectTarget = blobSrv.URL + "/logs/42?sig=abc"
	got, err := c.JobLogTail(context.Background(), "o", "r", 42, 0)
	if err != nil {
		t.Fatalf("JobLogTail() = %v", err)
	}
	if apiAuth != "Bearer tok_value" || blobAuth != "" || blobCookie != "" {
		t.Fatalf("auth headers: api=%q blob=%q cookie=%q; want auth sent to API and stripped on cross-origin redirect", apiAuth, blobAuth, blobCookie)
	}
	if got != strings.TrimSpace(blobBody) {
		t.Fatalf("JobLogTail() = %q, want %q", got, strings.TrimSpace(blobBody))
	}

	// Disallowed redirect hosts (non-GitHub/Azure) are refused.
	for _, bad := range []string{"https://evil.example/log", "http://evil.example/log", "ftp://github.com/log"} {
		redirectTarget = bad
		if _, err := c.JobLogTail(context.Background(), "o", "r", 42, 0); err == nil || !strings.Contains(err.Error(), "refusing job log redirect") {
			t.Fatalf("JobLogTail(redirect %q) = %v; want redirect refusal", bad, err)
		}
	}

	// Non-2xx status becomes *Error.
	apiStatus = http.StatusForbidden
	if _, err := c.JobLogTail(context.Background(), "o", "r", 42, 0); !Forbidden(err) {
		t.Fatalf("JobLogTail(403) = %v; want Forbidden", err)
	}
	apiStatus = http.StatusFound

	if got := jobLogClient(&http.Client{}, nil).Timeout; got != 60*time.Second {
		t.Fatalf("jobLogClient(zero timeout).Timeout = %v, want 60s", got)
	}
	if got := jobLogClient(&http.Client{Timeout: 5 * time.Second}, nil).Timeout; got != 5*time.Second {
		t.Fatalf("jobLogClient(5s timeout).Timeout = %v, want 5s", got)
	}
	// Custom CheckRedirect is chained and >10 redirects stops.
	redirectTarget = blobSrv.URL + "/logs/42"
	chained := false
	cChained := Client{Auth: "Bearer tok_value", API: apiSrv.URL, HTTP: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			chained = true
			return nil
		},
	}}
	if _, err := cChained.JobLogTail(context.Background(), "o", "r", 42, 0); err != nil || !chained {
		t.Fatalf("JobLogTail(custom CheckRedirect) = %v, chained=%v", err, chained)
	}
	redirectTarget = apiSrv.URL + "/repos/o/r/actions/jobs/42/logs"
	if _, err := c.JobLogTail(context.Background(), "o", "r", 42, 0); err == nil || !strings.Contains(err.Error(), "10 redirects") {
		t.Fatalf("JobLogTail(redirect loop) = %v; want 10 redirects error", err)
	}

	// Redirect allowlist rules for production HTTPS API vs loopback API.
	prodAPI, _ := url.Parse("https://api.github.com")
	localAPI, _ := url.Parse("http://127.0.0.1:9999")
	for _, tc := range []struct {
		target string
		api    *url.URL
		want   bool
	}{
		{"https://api.github.com/x", prodAPI, true},
		{"https://github.com/x", prodAPI, true},
		{"https://pipelines.actions.githubusercontent.com/x", prodAPI, true},
		{"https://githubusercontent.com/x", prodAPI, true},
		{"https://results.blob.core.windows.net/x", prodAPI, true},
		{"https://evil.example/x", prodAPI, false},
		{"http://127.0.0.1:8080/x", prodAPI, false},
		{"http://localhost:8080/x", localAPI, true},
		{"https://127.0.0.1:8443/x", localAPI, true},
		{"http://evil.example/x", localAPI, false},
	} {
		u, _ := url.Parse(tc.target)
		if got := allowedJobLogRedirect(u, tc.api); got != tc.want {
			t.Errorf("allowedJobLogRedirect(%q, %v) = %v, want %v", tc.target, tc.api, got, tc.want)
		}
	}
	if allowedJobLogRedirect(nil, prodAPI) || sameOrigin(nil, prodAPI) {
		t.Fatal("nil URL must return false")
	}
	uHTTPS, _ := url.Parse("https://api.github.com:443/a")
	uHTTP, _ := url.Parse("http://api.github.com:80/a")
	if !sameOrigin(prodAPI, uHTTPS) || sameOrigin(prodAPI, uHTTP) {
		t.Fatal("sameOrigin failed default port comparison")
	}

	// Bounded download cap, whole-line UTF-8 tailing, and full-buffer secret scanning before slicing.
	gotTail, err := readJobLogTail(strings.NewReader("alpha\nbeta\ngamma\ndelta\n"), 1024, 12)
	if err != nil || gotTail != "gamma\ndelta" {
		t.Fatalf("readJobLogTail(exact line boundary) = %q, %v; want gamma\\ndelta", gotTail, err)
	}
	gotPartial, err := readJobLogTail(strings.NewReader("first-long-line\nsecond\nthird\n"), 1024, 16)
	if err != nil || gotPartial != "second\nthird" {
		t.Fatalf("readJobLogTail(skip partial first line) = %q, %v; want second\\nthird", gotPartial, err)
	}
	gotUTF8, err := readJobLogTail(strings.NewReader("ééééé"), 1024, 5)
	if err != nil || gotUTF8 != "éé" {
		t.Fatalf("readJobLogTail(single-line UTF-8) = %q, %v; want éé", gotUTF8, err)
	}
	gotTrunc, err := readJobLogTail(strings.NewReader("line1\nline2\nline3\nline4\nline5\n"), 20, 64)
	if err != nil || gotTrunc != "[job log truncated at download limit]\nline1\nline2\nline3" {
		t.Fatalf("readJobLogTail(download cap) = %q, %v; want truncation notice without partial trailing line", gotTrunc, err)
	}
	gotSingleTrunc, err := readJobLogTail(strings.NewReader(strings.Repeat("x", 40)), 20, 64)
	if err != nil || gotSingleTrunc != "" {
		t.Fatalf("readJobLogTail(single-line download cap) = %q, %v; want empty tail", gotSingleTrunc, err)
	}
	// Secret appearing before the tail slice is still caught because scanning happens before slicing.
	tokPrefix := "gh" + "p_"
	fakeTok := tokPrefix + strings.Repeat("a1B2", 9)
	gotScrub, err := readJobLogTail(strings.NewReader("secret="+fakeTok+"\n"+strings.Repeat("ok line\n", 20)), 4096, 32)
	if err != nil || strings.Contains(gotScrub, tokPrefix) || gotScrub != "[credential withheld: GitHub token]" {
		t.Fatalf("readJobLogTail(secret before tail) = %q, %v", gotScrub, err)
	}
	// A token crossing downloadLimit is caught by the bounded scan lookahead instead of leaking a partial fragment.
	cutPrefix := "line1\nsecret="
	gotSplit, err := readJobLogTail(strings.NewReader(cutPrefix+fakeTok+"\n"), int64(len(cutPrefix)+12), 64)
	if err != nil || strings.Contains(gotSplit, tokPrefix) || gotSplit != "[credential withheld: GitHub token]" {
		t.Fatalf("readJobLogTail(secret crossing downloadLimit) = %q, %v", gotSplit, err)
	}
	// Oversized streams stay bounded by downloadLimit + jobLogScanLookahead.
	large := strings.NewReader(strings.Repeat("ok line\n", 2048))
	gotLarge, err := readJobLogTail(large, 20, 64)
	if err != nil || gotLarge != "[job log truncated at download limit]\nok line\nok line" {
		t.Fatalf("readJobLogTail(large stream) = %q, %v", gotLarge, err)
	}
	if gotRead := large.Size() - int64(large.Len()); gotRead > 20+jobLogScanLookahead {
		t.Fatalf("readJobLogTail(large stream) read %d bytes, want <= %d", gotRead, 20+jobLogScanLookahead)
	}
}

func TestAccountEmailAndBotFor(t *testing.T) {
	if got := (Account{Login: "agy-sdlc[bot]", ID: 42}).Email(); got != "42+agy-sdlc[bot]@users.noreply.github.com" {
		t.Fatalf("Email() = %q", got)
	}
	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/installations":
			switch mode {
			case "install-err":
				http.Error(w, "boom", http.StatusBadGateway)
			case "empty":
				_, _ = w.Write([]byte(`{"installations":[]}`))
			default:
				_, _ = w.Write([]byte(`{"installations":[{"app_slug":"agy-sdlc"}]}`))
			}
		case "/users/agy-sdlc[bot]":
			if mode == "user-err" {
				http.Error(w, "missing", http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"id":99}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := Client{Auth: "Bearer tok", API: srv.URL}
	bot, err := BotFor(context.Background(), c)
	if err != nil || bot.Login != "agy-sdlc[bot]" || bot.ID != 99 {
		t.Fatalf("BotFor() = %+v, %v", bot, err)
	}
	for _, tc := range []struct {
		mode, want string
	}{
		{"install-err", "find the App's installation"},
		{"empty", "isn't installed anywhere"},
		{"user-err", "read the App's bot account"},
	} {
		mode = tc.mode
		if _, err := BotFor(context.Background(), c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("BotFor(%s) = %v; want %q", tc.mode, err, tc.want)
		}
	}
}

func TestClientDownload(t *testing.T) {
	t.Parallel()
	var cdnAuth string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("downloaded-log-body"))
	}))
	defer cdn.Close()

	var originAuth string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originAuth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, cdn.URL+"/file.log", http.StatusFound)
		case "/huge":
			_, _ = w.Write([]byte("0123456789abcdef"))
		default:
			_, _ = w.Write([]byte("direct-ok"))
		}
	}))
	defer origin.Close()

	c := Client{Auth: "Bearer secret-tok", API: origin.URL}
	var buf bytes.Buffer
	n, err := c.Download(context.Background(), origin.URL+"/redirect", &buf, 1024)
	if err != nil || n != int64(len("downloaded-log-body")) || buf.String() != "downloaded-log-body" {
		t.Fatalf("Download(redirect) = (%d, %q, %v)", n, buf.String(), err)
	}
	if originAuth != "Bearer secret-tok" {
		t.Fatalf("origin Authorization = %q, want Bearer secret-tok", originAuth)
	}
	if cdnAuth != "" {
		t.Fatalf("cross-origin redirect leaked Authorization %q", cdnAuth)
	}

	buf.Reset()
	if _, err := c.Download(context.Background(), origin.URL+"/huge", &buf, 8); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("Download(oversize) = %v, want size cap error", err)
	}

	prod := Client{Auth: "Bearer secret-tok", API: "https://api.github.com"}
	if _, err := prod.Download(context.Background(), "http://github.com/user-attachments/files/1/app.log", &buf, 1024); err == nil {
		t.Fatal("Download(non-https in prod) = nil, want error")
	}
	if _, err := prod.Download(context.Background(), "://bad-url", &buf, 1024); err == nil {
		t.Fatal("Download(bad URL) = nil, want error")
	}
	if _, err := (Client{API: "://bad-api"}).Download(context.Background(), "https://github.com/x", &buf, 1024); err == nil {
		t.Fatal("Download(bad API) = nil, want error")
	}
	if _, err := (Client{}).Download(context.Background(), "http://github.com/x", &buf, 1024); err == nil {
		t.Fatal("Download(default API non-https) = nil, want error")
	}

	// Non-2xx status, default maxBytes <= 0, writer error, and isGitHubAuthHost checks.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			http.Error(w, "nope", http.StatusNotFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/ok":
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer errSrv.Close()
	cErr := Client{Auth: "Bearer tok", API: errSrv.URL}
	buf.Reset()
	if n, err := cErr.Download(context.Background(), errSrv.URL+"/ok", &buf, 0); err != nil || n != 2 || buf.String() != "ok" {
		t.Fatalf("Download(default maxBytes) = (%d, %q, %v)", n, buf.String(), err)
	}
	if _, err := cErr.Download(context.Background(), errSrv.URL+"/missing", &buf, 1024); err == nil {
		t.Fatal("Download(404) = nil, want error")
	}
	if _, err := cErr.Download(context.Background(), errSrv.URL+"/ok", errWriter{}, 1024); err == nil {
		t.Fatal("Download(writer error) = nil, want error")
	}
	if _, err := cErr.Download(context.Background(), errSrv.URL+"/loop", &buf, 1024); err == nil || !strings.Contains(err.Error(), "redirected 10 times") {
		t.Fatalf("Download(redirect loop) = %v, want 10-redirect error", err)
	}

	// Custom HTTP client with zero timeout + CheckRedirect hook and non-HTTPS redirect refusal.
	var prevCalled bool
	cCustom := Client{
		Auth: "Bearer tok",
		API:  origin.URL,
		HTTP: &http.Client{
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				prevCalled = true
				return errors.New("blocked https://cdn.example.com/a.log?jwt=nested-secret")
			},
		},
	}
	_, customErr := cCustom.Download(context.Background(), origin.URL+"/redirect?init=origin-secret", &buf, 1024)
	if customErr == nil {
		t.Fatalf("Download(prev CheckRedirect) = nil, prevCalled=%v, want error", prevCalled)
	}
	if !prevCalled {
		t.Fatal("Download(prev CheckRedirect) did not invoke previous CheckRedirect")
	}
	customMsg := customErr.Error()
	if strings.Contains(customMsg, "nested-secret") || strings.Contains(customMsg, "origin-secret") {
		t.Fatal("Download(prev CheckRedirect) leaked secret query parameter in error")
	}
	if !strings.Contains(customMsg, origin.URL+"/redirect") {
		t.Fatalf("Download(prev CheckRedirect) missing clean URL %q in error", origin.URL+"/redirect")
	}

	// Signed CDN redirect timeout strips query parameters and omits raw nested URLs.
	slowCDN := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer slowCDN.Close()
	redirOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, slowCDN.URL+"/file.log?jwt=cdn-signed-secret&sig=deadbeef", http.StatusFound)
	}))
	defer redirOrigin.Close()
	cTimeout := Client{
		Auth: "Bearer tok",
		API:  redirOrigin.URL,
		HTTP: &http.Client{Timeout: 40 * time.Millisecond},
	}
	_, timeoutErr := cTimeout.Download(context.Background(), redirOrigin.URL+"/att?token=initial-secret", &buf, 1024)
	if timeoutErr == nil {
		t.Fatal("Download(signed CDN timeout) = nil, want timeout error")
	}
	timeoutMsg := timeoutErr.Error()
	if strings.Contains(timeoutMsg, "cdn-signed-secret") || strings.Contains(timeoutMsg, "deadbeef") || strings.Contains(timeoutMsg, "initial-secret") {
		t.Fatal("Download(signed CDN timeout) leaked secret query parameter in error")
	}
	if !strings.Contains(timeoutMsg, redirOrigin.URL+"/att") {
		t.Fatalf("Download(signed CDN timeout) missing clean URL %q in error", redirOrigin.URL+"/att")
	}
	if !strings.Contains(timeoutMsg, "Get failed") {
		t.Fatal("Download(signed CDN timeout) missing \"Get failed\" in error")
	}
	if got := downloadError("https://github.com/a.log", errors.New("boom")).Error(); !strings.Contains(got, "https://github.com/a.log") || !strings.Contains(got, "request failed") {
		t.Fatalf("downloadError(non-url error) = %q", got)
	}
	dc := downloadClient(&http.Client{}, false)
	origReq, _ := http.NewRequest(http.MethodGet, "https://github.com/user-attachments/files/1/a.log", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "http://cdn.example.com/a.log", nil)
	if err := dc.CheckRedirect(nextReq, []*http.Request{origReq}); err == nil || !strings.Contains(err.Error(), "non-https") {
		t.Fatalf("downloadClient non-https redirect = %v, want refusal", err)
	}
	ghU, _ := url.Parse("https://github.com/user-attachments/files/1/a.log")
	apiU, _ := url.Parse("https://api.github.com/repos/o/r")
	extU, _ := url.Parse("https://cdn.example.com/a.log")
	if !isGitHubAuthHost(ghU, apiU) || !isGitHubAuthHost(apiU, apiU) || isGitHubAuthHost(extU, apiU) {
		t.Fatal("isGitHubAuthHost returned unexpected result")
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("write boom") }
