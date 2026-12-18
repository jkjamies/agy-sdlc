package page

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

type apiResult struct {
	OK      bool   `json:"ok"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
	Final   bool   `json:"final,omitempty"`
}

type apiActionRequest struct {
	ID    string `json:"id"`
	Asked string `json:"asked"`
	Model string `json:"model"`
}

// apiRoute dispatches /<key>/api/* endpoints behind ServeHTTP's Host and key
// guards. It reports whether rest matched an API path.
func (p *Page) apiRoute(w http.ResponseWriter, r *http.Request, rest string) bool {
	sub, ok := strings.CutPrefix(rest, "api/")
	if !ok {
		return false
	}
	isRead := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case sub == "events":
		p.apiEvents(w, r)
	case sub == "board":
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return true
		}
		p.apiBoard(w, r)
	case sub == "archive":
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return true
		}
		p.apiArchive(w, r)
	case sub == "usage":
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return true
		}
		p.apiUsage(w, r)
	case strings.HasPrefix(sub, "records/"):
		tail := strings.TrimPrefix(sub, "records/")
		if id, relPath, ok := strings.Cut(tail, "/verify-media/"); ok {
			if id == "" || strings.Contains(id, "/") || relPath == "" {
				writeAPIError(w, http.StatusNotFound, "not found")
				return true
			}
			if !isRead {
				writeAPIMethodNotAllowed(w, "GET, HEAD")
				return true
			}
			p.apiVerifyMedia(w, r, id, relPath)
			return true
		}
		if id, relPath, ok := strings.Cut(tail, "/repro-media/"); ok {
			if id == "" || strings.Contains(id, "/") || relPath == "" {
				writeAPIError(w, http.StatusNotFound, "not found")
				return true
			}
			if !isRead {
				writeAPIMethodNotAllowed(w, "GET, HEAD")
				return true
			}
			p.apiReproMedia(w, r, id, relPath)
			return true
		}
		if strings.Contains(tail, "/") || tail == "" {
			writeAPIError(w, http.StatusNotFound, "not found")
			return true
		}
		if !isRead {
			writeAPIMethodNotAllowed(w, "GET, HEAD")
			return true
		}
		p.apiRecord(w, r, tail)
	case strings.HasPrefix(sub, "actions/"):
		kind := strings.TrimPrefix(sub, "actions/")
		if !slices.Contains(Kinds, kind) {
			writeAPIError(w, http.StatusNotFound, "not found")
			return true
		}
		if r.Method != http.MethodPost {
			writeAPIMethodNotAllowed(w, http.MethodPost)
			return true
		}
		p.apiAction(w, r, kind)
	case sub == "setup" || strings.HasPrefix(sub, "setup/"):
		p.apiSetupRoute(w, r, strings.TrimPrefix(sub, "setup"))
	default:
		writeAPIError(w, http.StatusNotFound, "not found")
	}
	return true
}

// apiFromPage enforces that a JSON API POST carries the page's exact Origin
// and, when sent by the browser, Sec-Fetch-Site: same-origin.
func (p *Page) apiFromPage(r *http.Request) bool {
	if r.Header.Get("Origin") != "http://"+p.Addr {
		return false
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		return false
	}
	return true
}

func isJSONContentType(raw string) bool {
	media, _, err := mime.ParseMediaType(raw)
	return err == nil && media == "application/json"
}

func (p *Page) decodeAPIJSON(w http.ResponseWriter, r *http.Request, limit int64, dst any) bool {
	if !p.apiFromPage(r) {
		writeAPIError(w, http.StatusForbidden, "an action must come from the page itself")
		return false
	}
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		writeAPIError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if dst == nil {
		// Still enforce body size cap and reject malformed non-empty payloads.
		var empty map[string]any
		err := decodeSingleJSON(r.Body, &empty, true)
		return handleDecodeError(w, err)
	}
	err := decodeSingleJSON(r.Body, dst, false)
	return handleDecodeError(w, err)
}

func decodeSingleJSON(r io.Reader, dst any, allowEmpty bool) error {
	dec := json.NewDecoder(r)
	if err := dec.Decode(dst); err != nil {
		if allowEmpty && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing JSON data")
		}
		return err
	}
	return nil
}

func handleDecodeError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "request body exceeds size limit")
		return false
	}
	writeAPIError(w, http.StatusBadRequest, "invalid JSON request body")
	return false
}

func writeAPIJSON(w http.ResponseWriter, code int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"ok":false,"error":"failed to encode response"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write(raw)
}

func scrubAPIError(msg string, secrets ...string) string {
	s := plain(msg)
	if len(secretscan.Found(s)) > 0 {
		return "request failed (error detail withheld: matched credential pattern)"
	}
	for _, secret := range secrets {
		if sec := strings.TrimSpace(secret); sec != "" && strings.Contains(s, sec) {
			return "request failed (error detail withheld: echoed submitted secret)"
		}
	}
	return s
}

func writeAPIError(w http.ResponseWriter, code int, msg string) {
	writeAPIErrorWithSecrets(w, code, msg)
}

func writeAPIErrorWithSecrets(w http.ResponseWriter, code int, msg string, secrets ...string) {
	writeAPIJSON(w, code, apiResult{OK: false, Error: scrubAPIError(msg, secrets...)})
}

func writeAPIMethodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeAPIError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (p *Page) apiAction(w http.ResponseWriter, r *http.Request, kind string) {
	var req apiActionRequest
	if !p.decodeAPIJSON(w, r, maxForm, &req) {
		return
	}
	a := Action{Kind: kind, ID: req.ID, Asked: req.Asked, Model: strings.TrimSpace(req.Model)}
	if kind == ActionAdopt {
		a.ID = strings.TrimSpace(a.ID)
	}
	if needsRecordID(kind) && !store.ValidID(a.ID) {
		writeAPIError(w, http.StatusBadRequest, "no such record")
		return
	}
	if kind == ActionApprove && strings.TrimSpace(a.Asked) == "" {
		writeAPIError(w, http.StatusBadRequest, "missing required asked stamp")
		return
	}
	if kind == ActionAdopt && (a.ID == "" || len(a.ID) > maxAdoptIDLen) {
		writeAPIError(w, http.StatusBadRequest, "no such pull request or record")
		return
	}
	said, err := p.Act(r.Context(), a)
	if err != nil {
		writeAPIError(w, http.StatusConflict, err.Error())
		return
	}
	p.notifyMutation("board", a.ID)
	writeAPIJSON(w, http.StatusOK, apiResult{OK: true, Message: plain(said)})
}

func plainSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = plain(s)
	}
	return out
}
