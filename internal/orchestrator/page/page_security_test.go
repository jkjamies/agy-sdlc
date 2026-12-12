package page

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeadersAndGuards(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.withSetup(&setupFake{}, true)

	// Host header guard blocks DNS rebinding.
	for _, badHost := range []string{"evil.example:8249", "localhost:8249", "127.0.0.1:9999"} {
		req := httptest.NewRequest(http.MethodGet, "http://"+badHost+"/"+testKey+"/", nil)
		w := httptest.NewRecorder()
		f.page.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("Host %q = %d; want 403", badHost, w.Code)
		}
	}

	// Constant-time key guard blocks root and wrong keys.
	wRoot := f.get(t, "/")
	if wRoot.Code != http.StatusNotFound || !strings.Contains(wRoot.Body.String(), "agy-orchestrator page") {
		t.Errorf("GET / = %d %q", wRoot.Code, wRoot.Body.String())
	}
	for _, badPath := range []string{"/wrong/", "/wrong/api/board", "/" + testKey[:len(testKey)-1] + "X/"} {
		if w := f.get(t, badPath); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", badPath, w.Code)
		}
	}

	// Strict CSP and framing/referrer headers on both SPA and JSON API responses.
	for _, p := range []string{"/" + testKey + "/", "/" + testKey + "/api/board", "/" + testKey + "/api/setup"} {
		w := f.get(t, p)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", p, w.Code)
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{
			"default-src 'none'",
			"script-src 'self'",
			"style-src 'self'",
			"media-src 'self'",
			"frame-ancestors 'none'",
			"base-uri 'none'",
		} {
			if !strings.Contains(csp, want) {
				t.Errorf("%s CSP missing %q: %s", p, want, csp)
			}
		}
		for _, bad := range []string{"unsafe-inline", "unsafe-eval", "http://", "https://"} {
			if strings.Contains(csp, bad) {
				t.Errorf("%s CSP contains forbidden %q: %s", p, bad, csp)
			}
		}
		if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("%s X-Frame-Options = %q", p, got)
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s X-Content-Type-Options = %q", p, got)
		}
		if got := w.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Errorf("%s Referrer-Policy = %q", p, got)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s Cache-Control = %q", p, got)
		}
	}

	// POST guards: wrong Origin, cross-site Sec-Fetch-Site, wrong Content-Type, oversized body.
	post := func(path, body, ct, origin, fetchSite string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://"+testAddr+path, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", fetchSite)
		}
		w := httptest.NewRecorder()
		f.page.ServeHTTP(w, req)
		return w
	}
	if w := post("/"+testKey+"/api/actions/pause", `{}`, "application/json", "http://evil.example", "same-origin"); w.Code != http.StatusForbidden {
		t.Errorf("wrong Origin = %d; want 403", w.Code)
	}
	if w := post("/"+testKey+"/api/actions/pause", `{}`, "application/json", "http://"+testAddr, "cross-site"); w.Code != http.StatusForbidden {
		t.Errorf("cross-site Sec-Fetch-Site = %d; want 403", w.Code)
	}
	if w := post("/"+testKey+"/api/actions/pause", `{}`, "text/plain", "http://"+testAddr, "same-origin"); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain Content-Type = %d; want 415", w.Code)
	}
	oversized := `{"id":"` + strings.Repeat("a", maxForm+100) + `"}`
	if w := post("/"+testKey+"/api/actions/pause", oversized, "application/json", "http://"+testAddr, "same-origin"); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body = %d; want 413", w.Code)
	}
}

func TestPlainAndHTTPSURLSanitization(t *testing.T) {
	t.Parallel()
	// plain strips bidi override and control runes while keeping \n and \t.
	in := "ok\x00\u202Eevil\n\tline2\x1b[31m"
	got := plain(in)
	if strings.ContainsRune(got, '\u202E') || strings.ContainsRune(got, '\x00') || strings.ContainsRune(got, '\x1b') {
		t.Fatalf("plain kept unsafe runes: %q", got)
	}
	if !strings.Contains(got, "\n\tline2") {
		t.Fatalf("plain stripped newline/tab: %q", got)
	}

	// httpsURL accepts only credential-free https URLs.
	for _, bad := range []string{
		"", "http://example.com", "javascript:alert(1)", "data:text/html,hi",
		"https://user:pass@example.com/a", "https:///nohost", "://bad",
	} {
		if u := httpsURL(bad); u != "" {
			t.Errorf("httpsURL(%q) = %q; want empty", bad, u)
		}
	}
	if u := httpsURL("https://github.com/octo/app/pull/1"); u != "https://github.com/octo/app/pull/1" {
		t.Errorf("httpsURL(valid) = %q", u)
	}
}
