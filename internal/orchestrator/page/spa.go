package page

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed all:dist
var spaDistFS embed.FS

const spaCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// spaV2Route serves the embedded TypeScript SPA preview under /<key>/v2/ and
// /<key>/v2/assets/* behind ServeHTTP's Host and constant-time key guards.
func (p *Page) spaV2Route(w http.ResponseWriter, r *http.Request, rest string) bool {
	if rest == "v2" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeMethodNotAllowed(w, "GET, HEAD")
			return true
		}
		http.Redirect(w, r, "/"+p.Key+"/v2/", http.StatusFound)
		return true
	}
	sub, ok := strings.CutPrefix(rest, "v2/")
	if !ok {
		return false
	}
	p.serveSPA(w, r, "/"+p.Key+"/v2/", sub)
	return true
}

func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (p *Page) serveSPA(w http.ResponseWriter, r *http.Request, baseHref, sub string) {
	w.Header().Set("Content-Security-Policy", spaCSP)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, "GET, HEAD")
		return
	}
	if assetRel, isAsset := strings.CutPrefix(sub, "assets/"); isAsset {
		p.serveSPAAsset(w, r, assetRel)
		return
	}
	raw, err := fs.ReadFile(spaDistFS, "dist/index.html")
	if err != nil {
		http.Error(w, "SPA bundle unavailable", http.StatusInternalServerError)
		return
	}
	// Rewrite Vite's relative ./assets/ references to the key-scoped mount so
	// deep client-side routes work cleanly under base-uri 'none'.
	html := strings.ReplaceAll(string(raw), `"./assets/`, `"`+baseHref+`assets/`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(html))
	}
}

func (p *Page) serveSPAAsset(w http.ResponseWriter, r *http.Request, assetRel string) {
	if assetRel == "" || assetRel == "." || strings.Contains(assetRel, "..") || strings.Contains(assetRel, "/") || strings.Contains(assetRel, "\\") {
		http.NotFound(w, r)
		return
	}
	raw, err := fs.ReadFile(spaDistFS, "dist/assets/"+assetRel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ct := mime.TypeByExtension(path.Ext(assetRel))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
}
