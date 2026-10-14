// Package intake receives webhooks from GitHub and Jira, for when the
// orchestrator runs where they can reach it, such as Cloud Run. Locally it
// polls instead, and needs no public endpoint.
//
// An event is only a hint. A verified one starts a pass sooner, and the pass
// reads everything it acts on from the source again, so nothing in an
// event's body is trusted, or even parsed. Each event must be signed with
// its webhook's secret: an HMAC-SHA256 of the raw body, in GitHub's
// X-Hub-Signature-256 or Jira's X-Hub-Signature, compared in constant time.
// A delivery seen before is answered and dropped, so retries and replays
// start nothing.
package intake

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"sync"
)

// maxBody bounds an event. Issue, comment and review events are a few
// kilobytes; one far past that is refused unread.
const maxBody = 5 << 20

// maxSeen bounds the deliveries remembered. The oldest are forgotten past
// it: a replay that old starts one pass, which reads the sources again and
// does what polling would have done.
const maxSeen = 4096

// Handler serves POST /webhooks/github, POST /webhooks/jira and GET /healthz.
type Handler struct {
	// The webhooks' secrets. A source without one is refused.
	GitHubSecret, JiraSecret []byte
	// Trigger asks for a pass soon. It must not block.
	Trigger func()

	mu    sync.Mutex
	seen  map[string]bool
	order []string
}

// githubEvents are the events that can change what a pass does. Anything
// else, such as the ping GitHub sends when a webhook is made, is answered
// and starts nothing.
var githubEvents = map[string]bool{
	"issues": true, "issue_comment": true, "pull_request": true,
	"pull_request_review": true, "pull_request_review_comment": true, "pull_request_review_thread": true,
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		io.WriteString(w, "ok\n")
	case "/webhooks/github":
		h.receive(w, r, "github", h.GitHubSecret, "X-Hub-Signature-256", "X-GitHub-Delivery",
			githubEvents[r.Header.Get("X-GitHub-Event")])
	case "/webhooks/jira":
		// Jira sends only the events its webhook was set up for.
		h.receive(w, r, "jira", h.JiraSecret, "X-Hub-Signature", "X-Atlassian-Webhook-Identifier", true)
	default:
		http.NotFound(w, r)
	}
}

// receive verifies one event and, the first time a delivery is seen, asks
// for a pass when the event matters. Answers carry no detail beyond the
// status, and only 200 means delivered: Jira retries anything else.
func (h *Handler) receive(w http.ResponseWriter, r *http.Request, source string, secret []byte, sigHeader, idHeader string, matters bool) {
	if len(secret) == 0 {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	if !Signed(secret, body, r.Header.Get(sigHeader)) {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	id := r.Header.Get(idHeader)
	if id == "" || len(id) > 128 {
		http.Error(w, "no delivery ID", http.StatusBadRequest)
		return
	}
	if h.first(source+":"+id) && matters && h.Trigger != nil {
		h.Trigger()
	}
	io.WriteString(w, "ok\n")
}

// Signed reports whether header is "sha256=" and the hex HMAC-SHA256 of
// body under secret, as GitHub and Jira both send it.
func Signed(secret, body []byte, header string) bool {
	hexSig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(secret) == 0 {
		return false
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// first reports whether a delivery is new, and remembers it.
func (h *Handler) first(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil {
		h.seen = map[string]bool{}
	}
	if h.seen[key] {
		return false
	}
	h.seen[key] = true
	h.order = append(h.order, key)
	if len(h.order) > maxSeen {
		delete(h.seen, h.order[0])
		h.order = h.order[1:]
	}
	return true
}
