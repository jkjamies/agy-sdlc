package page

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

//go:embed all:dist
var spaDistFS embed.FS

const spaCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; media-src 'self'; font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// spaRoute serves the embedded TypeScript SPA at /<key>/, /<key>/assets/*,
// and valid client-side navigation routes behind ServeHTTP's Host and
// constant-time key guards. Legacy /<key>/v2* bookmarks redirect to /<key>/*.
func (p *Page) spaRoute(w http.ResponseWriter, r *http.Request, rest string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, "GET, HEAD")
		return
	}
	if rest == "v2" {
		target := "/" + p.Key + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if tail, isV2 := strings.CutPrefix(rest, "v2/"); isV2 {
		target := "/" + p.Key + "/" + tail
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if assetRel, isAsset := strings.CutPrefix(rest, "assets/"); isAsset {
		p.serveSPAAsset(w, r, assetRel)
		return
	}
	if !p.validSPARoute(rest) {
		http.NotFound(w, r)
		return
	}
	p.serveSPAIndex(w, r, "/"+p.Key+"/")
}

func (p *Page) validSPARoute(rest string) bool {
	trimmed := strings.TrimSuffix(rest, "/")
	switch trimmed {
	case "", "archive", "usage":
		return true
	case "setup":
		return p.Setup != nil
	}
	if sec, ok := strings.CutPrefix(trimmed, "setup/"); ok {
		return p.Setup != nil && sec != "" && !strings.Contains(sec, "/")
	}
	if recTail, ok := strings.CutPrefix(trimmed, "record/"); ok {
		id, sub, hasSub := strings.Cut(recTail, "/")
		if !store.ValidID(id) {
			return false
		}
		return !hasSub || sub == "left"
	}
	return false
}

func writeMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

func (p *Page) serveSPAIndex(w http.ResponseWriter, r *http.Request, baseHref string) {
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
