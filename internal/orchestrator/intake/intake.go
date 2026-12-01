// Package intake receives webhooks from GitHub and Jira, for when the
// orchestrator runs where they can reach it, such as Cloud Run. Locally it
// polls instead, and needs no public endpoint.
//
// An event is only a hint. A verified one starts a pass sooner, and the pass
// reads everything it acts on from the source again, so nothing in an
// event's body is trusted, or even parsed. Each event must be signed with
// its webhook's secret: an HMAC-SHA256 of the raw body, in GitHub's
// X-Hub-Signature-256 or Jira's X-Hub-Signature, compared in constant time.
//
// The signature covers the body alone, not the headers beside it, so
// deliveries are told apart by their signed bodies: a body seen before
// starts nothing, whatever delivery ID or event type comes with it. The
// worst anyone holding old deliveries can do is start passes no closer
// together than polling at its shortest interval would.
package intake

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sync"

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// maxBody bounds an event. Issue, comment and review events are a few
// kilobytes; a larger one is refused, and a body is never held whole: it is
// read straight through the signature check.
const maxBody = 1 << 20

// maxSeen bounds the deliveries remembered; the oldest are forgotten first.
const maxSeen = 4096

// maxInFlight bounds the events being read at once, so a flood of slow
// requests can't tie up the process that holds the owner's GitHub login.
const maxInFlight = 16

// Handler serves POST /webhooks/github, POST /webhooks/jira and GET /healthz.
type Handler struct {
	// The webhooks' secrets. A source without one is refused.
	GitHubSecret, JiraSecret []byte
	// Trigger asks for a pass soon. It must not block.
	Trigger func()

	mu       sync.Mutex
	inFlight int
	seen     map[string]bool
	order    []string
}

// githubEvents are the events that can change what a pass does. The event
// type is a header the signature doesn't cover, so this only keeps the
// ping a new webhook sends, and the like, from starting passes; it guards
// nothing.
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
		h.receive(w, r, task.SourceGitHub, h.GitHubSecret, "X-Hub-Signature-256", "X-GitHub-Delivery",
			githubEvents[r.Header.Get("X-GitHub-Event")])
	case "/webhooks/jira":
		// Jira sends only the events its webhook was set up for.
		h.receive(w, r, task.SourceJira, h.JiraSecret, "X-Hub-Signature", "X-Atlassian-Webhook-Identifier", true)
	default:
		http.NotFound(w, r)
	}
}

// signature is what both sources send: sha256= and 64 hex digits.
var signature = regexp.MustCompile(`^sha256=([0-9a-fA-F]{64})$`)

// receive verifies one event and, the first time its body is seen, asks
// for a pass when the event matters. Everything that can be checked without
// the body is checked first, and the body is read only through the MAC.
// Only 200 means delivered.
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
	if !h.enter() {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	defer h.leave()
	m := signature.FindStringSubmatch(r.Header.Get(sigHeader))
	if m == nil {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	if id := r.Header.Get(idHeader); id == "" || len(id) > 128 {
		http.Error(w, "no delivery ID", http.StatusBadRequest)
		return
	}
	if r.ContentLength > maxBody {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	mac := hmac.New(sha256.New, secret)
	if _, err := io.Copy(mac, http.MaxBytesReader(w, r.Body, maxBody)); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "unreadable", http.StatusBadRequest)
		}
		return
	}
	sum := mac.Sum(nil)
	got, _ := hex.DecodeString(m[1])
	if !hmac.Equal(got, sum) {
		http.Error(w, "not signed", http.StatusUnauthorized)
		return
	}
	if h.first(source+":"+hex.EncodeToString(sum)) && matters && h.Trigger != nil {
		h.Trigger()
	}
	io.WriteString(w, "ok\n")
}

// Signed reports whether header is "sha256=" and the hex HMAC-SHA256 of
// body under secret, as GitHub and Jira both send it.
func Signed(secret, body []byte, header string) bool {
	m := signature.FindStringSubmatch(header)
	if m == nil || len(secret) == 0 {
		return false
	}
	got, _ := hex.DecodeString(m[1])
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

func (h *Handler) enter() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.inFlight >= maxInFlight {
		return false
	}
	h.inFlight++
	return true
}

func (h *Handler) leave() {
	h.mu.Lock()
	h.inFlight--
	h.mu.Unlock()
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
