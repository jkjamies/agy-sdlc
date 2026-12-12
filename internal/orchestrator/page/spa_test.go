package page

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSPAV2PreviewRoutingSecurityAndCSP(t *testing.T) {
	t.Parallel()
	f := newFixture()

	// Bare /<key>/v2 redirects to /<key>/v2/.
	wRedir := f.get(t, "/"+testKey+"/v2")
	if wRedir.Code != http.StatusFound || wRedir.Header().Get("Location") != "/"+testKey+"/v2/" {
		t.Fatalf("GET /v2 = %d Location=%q; want 302 /%s/v2/", wRedir.Code, wRedir.Header().Get("Location"), testKey)
	}

	// POST rejected with 405.
	for _, path := range []string{"/" + testKey + "/v2", "/" + testKey + "/v2/", "/" + testKey + "/v2/assets/x.js"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+testAddr+path, nil)
		rec := httptest.NewRecorder()
		f.page.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d; want 405", path, rec.Code)
		}
	}

	// Host and key guards enforced.
	reqBadHost := httptest.NewRequest(http.MethodGet, "http://evil.example:8249/"+testKey+"/v2/", nil)
	wBadHost := httptest.NewRecorder()
	f.page.ServeHTTP(wBadHost, reqBadHost)
	if wBadHost.Code != http.StatusForbidden {
		t.Errorf("GET /v2/ wrong Host = %d; want 403", wBadHost.Code)
	}
	if wBadKey := f.get(t, "/wrong/v2/"); wBadKey.Code != http.StatusNotFound {
		t.Errorf("GET /v2/ wrong key = %d; want 404", wBadKey.Code)
	}

	// SPA entry and deep routes serve index.html with strict CSP and rewritten asset prefix.
	for _, path := range []string{"/" + testKey + "/v2/", "/" + testKey + "/v2/archive", "/" + testKey + "/v2/usage", "/" + testKey + "/v2/record/KW-1"} {
		w := f.get(t, path)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, w.Code)
		}
		csp := w.Header().Get("Content-Security-Policy")
		if csp != spaCSP {
			t.Errorf("%s CSP = %q; want %q", path, csp, spaCSP)
		}
		for _, bad := range []string{"unsafe-inline", "unsafe-eval"} {
			if strings.Contains(csp, bad) {
				t.Errorf("%s CSP contains %q: %s", path, bad, csp)
			}
		}
		if body := w.Body.String(); !strings.Contains(body, `"/`+testKey+`/v2/assets/`) {
			t.Errorf("%s did not rewrite asset prefix:\n%s", path, body)
		}
	}

	// Embedded assets serve with strict CSP and matching Content-Type.
	entries, err := fs.ReadDir(spaDistFS, "dist/assets")
	if err != nil || len(entries) == 0 {
		t.Fatalf("dist/assets missing: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		w := f.get(t, "/"+testKey+"/v2/assets/"+name)
		if w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Fatalf("GET asset %s = %d len=%d", name, w.Code, w.Body.Len())
		}
		if got := w.Header().Get("Content-Security-Policy"); got != spaCSP {
			t.Errorf("asset %s CSP = %q; want %q", name, got, spaCSP)
		}
		if strings.HasSuffix(name, ".js") && !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
			t.Errorf("JS asset %s Content-Type = %q", name, w.Header().Get("Content-Type"))
		}
		if strings.HasSuffix(name, ".css") && !strings.Contains(w.Header().Get("Content-Type"), "text/css") {
			t.Errorf("CSS asset %s Content-Type = %q", name, w.Header().Get("Content-Type"))
		}
	}

	// Missing and traversal asset paths return 404.
	for _, bad := range []string{"", "missing.js", "../index.html", "sub/a.js", `a\b.js`} {
		if w := f.get(t, "/"+testKey+"/v2/assets/"+bad); w.Code != http.StatusNotFound {
			t.Errorf("GET bad asset %q = %d; want 404", bad, w.Code)
		}
	}
}

func TestWebSourceForbidsDangerouslySetInnerHTML(t *testing.T) {
	t.Parallel()
	srcRoot := filepath.Join("..", "..", "..", "web", "src")
	err := filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(p, ".ts") && !strings.HasSuffix(p, ".tsx") {
			return nil
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if strings.Contains(string(raw), "dangerouslySetInnerHTML") {
			t.Errorf("%s uses forbidden dangerouslySetInnerHTML", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk web/src: %v", err)
	}
}
