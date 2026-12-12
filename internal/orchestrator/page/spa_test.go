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

func TestSPARootRoutingRedirectsAssetsAndCSP(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.withSetup(&setupFake{}, true)

	// Legacy /<key>/v2 and /<key>/v2/* bookmarks redirect cleanly to /<key>/*, preserving query parameters.
	for _, tc := range []struct {
		in, want string
	}{
		{"/" + testKey + "/v2", "/" + testKey + "/"},
		{"/" + testKey + "/v2?q=test", "/" + testKey + "/?q=test"},
		{"/" + testKey + "/v2/", "/" + testKey + "/"},
		{"/" + testKey + "/v2/record/KW-1", "/" + testKey + "/record/KW-1"},
		{"/" + testKey + "/v2/setup/edit?kind=account&name=work", "/" + testKey + "/setup/edit?kind=account&name=work"},
	} {
		w := f.get(t, tc.in)
		if w.Code != http.StatusFound || w.Header().Get("Location") != tc.want {
			t.Errorf("GET %s = %d Location=%q; want 302 %q", tc.in, w.Code, w.Header().Get("Location"), tc.want)
		}
	}

	// Non-GET/HEAD methods rejected with 405.
	for _, p := range []string{"/" + testKey + "/", "/" + testKey + "/archive", "/" + testKey + "/assets/x.js"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+testAddr+p, nil)
		rec := httptest.NewRecorder()
		f.page.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d; want 405", p, rec.Code)
		}
	}

	// SPA entry and all client-side routes serve index.html with strict CSP and key-scoped asset prefix.
	for _, p := range []string{
		"/" + testKey + "/",
		"/" + testKey + "/archive",
		"/" + testKey + "/usage",
		"/" + testKey + "/record/KW-1",
		"/" + testKey + "/record/KW-1/left",
		"/" + testKey + "/setup",
		"/" + testKey + "/setup/repos",
		"/" + testKey + "/setup/github",
	} {
		w := f.get(t, p)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", p, w.Code)
		}
		csp := w.Header().Get("Content-Security-Policy")
		if csp != spaCSP {
			t.Errorf("%s CSP = %q; want %q", p, csp, spaCSP)
		}
		if body := w.Body.String(); !strings.Contains(body, `"/`+testKey+`/assets/`) {
			t.Errorf("%s did not rewrite asset prefix:\n%s", p, body)
		}
		reqHead := httptest.NewRequest(http.MethodHead, "http://"+testAddr+p, nil)
		wHead := httptest.NewRecorder()
		f.page.ServeHTTP(wHead, reqHead)
		if wHead.Code != http.StatusOK || wHead.Body.Len() != 0 {
			t.Errorf("HEAD %s = %d len=%d", p, wHead.Code, wHead.Body.Len())
		}
	}

	// Unknown paths and invalid record subroutes return 404.
	for _, bad := range []string{
		"/" + testKey + "/nonexistent",
		"/" + testKey + "/record/",
		"/" + testKey + "/record/bad!id",
		"/" + testKey + "/record/KW-1/other",
		"/" + testKey + "/setup/a/b",
	} {
		if w := f.get(t, bad); w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d; want 404", bad, w.Code)
		}
	}

	// Setup routes return 404 when Setup is nil.
	fNoSetup := newFixture()
	if w := fNoSetup.get(t, "/"+testKey+"/setup"); w.Code != http.StatusNotFound {
		t.Errorf("GET /setup with nil Setup = %d; want 404", w.Code)
	}

	// Embedded assets serve with strict CSP and matching Content-Type.
	entries, err := fs.ReadDir(spaDistFS, "dist/assets")
	if err != nil || len(entries) == 0 {
		t.Fatalf("dist/assets missing: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		w := f.get(t, "/"+testKey+"/assets/"+name)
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
		reqHead := httptest.NewRequest(http.MethodHead, "http://"+testAddr+"/"+testKey+"/assets/"+name, nil)
		wHead := httptest.NewRecorder()
		f.page.ServeHTTP(wHead, reqHead)
		if wHead.Code != http.StatusOK || wHead.Body.Len() != 0 {
			t.Errorf("HEAD asset %s = %d len=%d", name, wHead.Code, wHead.Body.Len())
		}
	}

	// Missing and traversal asset paths return 404.
	for _, bad := range []string{"", ".", "missing.js", "../index.html", "sub/a.js", `a\b.js`} {
		if w := f.get(t, "/"+testKey+"/assets/"+bad); w.Code != http.StatusNotFound {
			t.Errorf("GET bad asset %q = %d; want 404", bad, w.Code)
		}
	}
}

func TestWebSourceForbidsDangerouslySetInnerHTMLAndInlineStyle(t *testing.T) {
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
		src := string(raw)
		if strings.Contains(src, "dangerouslySetInnerHTML") {
			t.Errorf("%s uses forbidden dangerouslySetInnerHTML", p)
		}
		if !strings.Contains(p, filepath.Join("src", "test")) && strings.Contains(src, "style={{") {
			t.Errorf("%s uses inline style={{}} which violates strict style-src 'self' CSP", p)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk web/src: %v", err)
	}
}
