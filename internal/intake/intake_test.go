package intake

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

var (
	githubSecret = []byte("github-webhook-secret")
	jiraSecret   = []byte("jira-webhook-secret")
)

func sign(secret []byte, body string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

type env struct {
	h     *Handler
	srv   *httptest.Server
	count atomic.Int32
}

// passes is how many passes the handler asked for.
func (e *env) passes() int { return int(e.count.Load()) }

func newEnv(t *testing.T) *env {
	e := &env{}
	e.h = &Handler{GitHubSecret: githubSecret, JiraSecret: jiraSecret, Trigger: func() { e.count.Add(1) }}
	e.srv = httptest.NewServer(e.h)
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) post(t *testing.T, path, body string, headers map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func github(body, event, delivery string, secret []byte) map[string]string {
	return map[string]string{"X-Hub-Signature-256": sign(secret, body), "X-GitHub-Event": event, "X-GitHub-Delivery": delivery}
}

func TestASignedEventStartsAPassOnce(t *testing.T) {
	e := newEnv(t)
	body := `{"action":"labeled"}`
	if code := e.post(t, "/webhooks/github", body, github(body, "issues", "d-1", githubSecret)); code != http.StatusOK || e.passes() != 1 {
		t.Fatalf("status %d, %d passes", code, e.passes())
	}
	// A retry or a replay of the same delivery is answered and starts nothing.
	if code := e.post(t, "/webhooks/github", body, github(body, "issues", "d-1", githubSecret)); code != http.StatusOK || e.passes() != 1 {
		t.Fatalf("status %d, %d passes; a delivery must start at most one pass", code, e.passes())
	}
	jira := `{"webhookEvent":"comment_created"}`
	if code := e.post(t, "/webhooks/jira", jira, map[string]string{"X-Hub-Signature": sign(jiraSecret, jira), "X-Atlassian-Webhook-Identifier": "d-1"}); code != http.StatusOK || e.passes() != 2 {
		t.Fatalf("status %d, %d passes; Jira's d-1 is not GitHub's", code, e.passes())
	}
}

func TestAnEventMustBeSignedWithItsOwnSecret(t *testing.T) {
	e := newEnv(t)
	body := `{"action":"labeled"}`
	for name, h := range map[string]map[string]string{
		"no signature":       {"X-GitHub-Event": "issues", "X-GitHub-Delivery": "d-1"},
		"another secret":     github(body, "issues", "d-2", []byte("guess")),
		"Jira's secret":      github(body, "issues", "d-3", jiraSecret),
		"sha1":               {"X-Hub-Signature-256": strings.Replace(sign(githubSecret, body), "sha256=", "sha1=", 1), "X-GitHub-Event": "issues", "X-GitHub-Delivery": "d-4"},
		"not hex":            {"X-Hub-Signature-256": "sha256=zz", "X-GitHub-Event": "issues", "X-GitHub-Delivery": "d-5"},
		"another body":       github(body+" ", "issues", "d-6", githubSecret),
		"the old header":     {"X-Hub-Signature": sign(githubSecret, body), "X-GitHub-Event": "issues", "X-GitHub-Delivery": "d-7"},
		"an empty signature": {"X-Hub-Signature-256": "sha256=", "X-GitHub-Event": "issues", "X-GitHub-Delivery": "d-8"},
	} {
		if code := e.post(t, "/webhooks/github", body, h); code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, code)
		}
	}
	if e.passes() != 0 {
		t.Fatalf("%d passes started by unsigned events", e.passes())
	}
}

func TestEventsThatChangeNothingStartNothing(t *testing.T) {
	e := newEnv(t)
	for i, event := range []string{"ping", "star", "push", ""} {
		body := fmt.Sprintf(`{"n":%d}`, i)
		if code := e.post(t, "/webhooks/github", body, github(body, event, fmt.Sprintf("d-%d", i), githubSecret)); code != http.StatusOK {
			t.Errorf("%q: status %d", event, code)
		}
	}
	if e.passes() != 0 {
		t.Fatalf("%d passes for events that change nothing", e.passes())
	}
}

func TestBadRequestsAreRefused(t *testing.T) {
	e := newEnv(t)
	body := `{}`
	big := strings.Repeat("x", maxBody+1)
	for name, c := range map[string]struct {
		path, body string
		headers    map[string]string
		want       int
	}{
		"no delivery ID":     {"/webhooks/github", body, map[string]string{"X-Hub-Signature-256": sign(githubSecret, body), "X-GitHub-Event": "issues"}, http.StatusBadRequest},
		"a long ID":          {"/webhooks/github", body, github(body, "issues", strings.Repeat("d", 129), githubSecret), http.StatusBadRequest},
		"too large":          {"/webhooks/github", big, github(big, "issues", "d-big", githubSecret), http.StatusRequestEntityTooLarge},
		"an unknown path":    {"/webhooks/gitlab", body, nil, http.StatusNotFound},
		"Jira, no ID":        {"/webhooks/jira", body, map[string]string{"X-Hub-Signature": sign(jiraSecret, body)}, http.StatusBadRequest},
		"Jira, no signature": {"/webhooks/jira", body, map[string]string{"X-Atlassian-Webhook-Identifier": "j-1"}, http.StatusUnauthorized},
	} {
		if code := e.post(t, c.path, c.body, c.headers); code != c.want {
			t.Errorf("%s: status %d, want %d", name, code, c.want)
		}
	}
	resp, err := http.Get(e.srv.URL + "/webhooks/github")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", resp.StatusCode)
	}
	if e.passes() != 0 {
		t.Fatalf("%d passes from refused requests", e.passes())
	}
}

func TestASourceWithoutASecretIsRefused(t *testing.T) {
	e := newEnv(t)
	e.h.JiraSecret = nil
	body := `{}`
	// Even an event signed with an empty key, which anyone can make.
	if code := e.post(t, "/webhooks/jira", body, map[string]string{"X-Hub-Signature": sign(nil, body), "X-Atlassian-Webhook-Identifier": "j-1"}); code != http.StatusNotFound || e.passes() != 0 {
		t.Fatalf("status %d, %d passes; a source with no secret must take nothing", code, e.passes())
	}
	if Signed(nil, []byte(body), sign(nil, body)) {
		t.Fatal("an empty secret verified a signature")
	}
}

func TestHealth(t *testing.T) {
	e := newEnv(t)
	resp, err := http.Get(e.srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestRememberedDeliveriesAreBounded(t *testing.T) {
	h := &Handler{}
	for i := 0; i <= maxSeen; i++ {
		h.first(fmt.Sprint(i))
	}
	if len(h.seen) != maxSeen || len(h.order) != maxSeen {
		t.Fatalf("remembers %d deliveries; at most %d", len(h.seen), maxSeen)
	}
	if !h.first("0") || h.first(fmt.Sprint(maxSeen)) {
		t.Fatal("the oldest delivery must be forgotten first, and the newest kept")
	}
}

// countingBody is a request body that counts what is read from it.
type countingBody struct {
	r    io.Reader
	read int
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += n
	return n, err
}
func (c *countingBody) Close() error { return nil }

func direct(h *Handler, path string, body io.ReadCloser, length int64, headers map[string]string) int {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Body, req.ContentLength = body, length
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestARequestThatCantBeGenuineIsRefusedUnread(t *testing.T) {
	h := &Handler{GitHubSecret: githubSecret, Trigger: func() {}}
	good := sign(githubSecret, "{}")
	for name, c := range map[string]struct {
		headers map[string]string
		length  int64
		want    int
	}{
		"no signature":      {map[string]string{"X-GitHub-Delivery": "d"}, 100, http.StatusUnauthorized},
		"no sha256= prefix": {map[string]string{"X-Hub-Signature-256": strings.TrimPrefix(good, "sha256="), "X-GitHub-Delivery": "d"}, 100, http.StatusUnauthorized},
		"SHA256=":           {map[string]string{"X-Hub-Signature-256": "SHA256=" + strings.TrimPrefix(good, "sha256="), "X-GitHub-Delivery": "d"}, 100, http.StatusUnauthorized},
		"a short signature": {map[string]string{"X-Hub-Signature-256": good[:40], "X-GitHub-Delivery": "d"}, 100, http.StatusUnauthorized},
		"no delivery ID":    {map[string]string{"X-Hub-Signature-256": good}, 100, http.StatusBadRequest},
		"said too large":    {map[string]string{"X-Hub-Signature-256": good, "X-GitHub-Delivery": "d"}, maxBody + 1, http.StatusRequestEntityTooLarge},
	} {
		body := &countingBody{r: strings.NewReader(strings.Repeat("x", 100))}
		if code := direct(h, "/webhooks/github", body, c.length, c.headers); code != c.want || body.read != 0 {
			t.Errorf("%s: status %d after reading %d bytes; want %d, unread", name, code, body.read, c.want)
		}
	}
}

func TestABodyIsNeverHeldWhole(t *testing.T) {
	h := &Handler{GitHubSecret: githubSecret, Trigger: func() {}}
	// A body of unknown length is read through the MAC, and stops at the cap.
	body := &countingBody{r: strings.NewReader(strings.Repeat("x", 3*maxBody))}
	code := direct(h, "/webhooks/github", body, -1, map[string]string{"X-Hub-Signature-256": sign(githubSecret, "{}"), "X-GitHub-Delivery": "d"})
	if code != http.StatusRequestEntityTooLarge || body.read > maxBody+64*1024 {
		t.Fatalf("status %d after reading %d bytes; want 413 near %d", code, body.read, maxBody)
	}
	// A body that fails part way is unreadable, not too large.
	broken := io.NopCloser(io.MultiReader(strings.NewReader("{"), iotest.ErrReader(errors.New("connection reset"))))
	if code := direct(h, "/webhooks/github", broken, -1, map[string]string{"X-Hub-Signature-256": sign(githubSecret, "{}"), "X-GitHub-Delivery": "d"}); code != http.StatusBadRequest {
		t.Fatalf("a broken body: status %d, want 400", code)
	}
}

func TestOnlySoManyRequestsAreReadAtOnce(t *testing.T) {
	h := &Handler{GitHubSecret: githubSecret, Trigger: func() {}}
	headers := map[string]string{"X-Hub-Signature-256": sign(githubSecret, "{}"), "X-GitHub-Delivery": "d"}
	var writers []*io.PipeWriter
	done := make(chan int, maxInFlight)
	for i := 0; i < maxInFlight; i++ {
		r, w := io.Pipe()
		writers = append(writers, w)
		go func() { done <- direct(h, "/webhooks/github", r, -1, headers) }()
	}
	// Wait until every slow request holds its place.
	for deadline := time.Now().Add(5 * time.Second); ; {
		h.mu.Lock()
		n := h.inFlight
		h.mu.Unlock()
		if n == maxInFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d requests in flight", n)
		}
		time.Sleep(time.Millisecond)
	}
	if code := direct(h, "/webhooks/github", io.NopCloser(strings.NewReader("{}")), 2, headers); code != http.StatusServiceUnavailable {
		t.Fatalf("status %d past the cap; want 503", code)
	}
	for _, w := range writers {
		w.Close()
	}
	for i := 0; i < maxInFlight; i++ {
		<-done
	}
	if code := direct(h, "/webhooks/github", io.NopCloser(strings.NewReader("{}")), 2, headers); code != http.StatusOK {
		t.Fatalf("status %d once the slow requests ended; want 200", code)
	}
}

func TestAReplayStartsNothingWhateverItsHeadersSay(t *testing.T) {
	e := newEnv(t)
	ping := `{"zen":"Keep it logically awesome."}`
	if code := e.post(t, "/webhooks/github", ping, github(ping, "ping", "d-0", githubSecret)); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	// The same signed body, under new delivery IDs and an event type that
	// would matter, is still the same delivery.
	for i := 1; i <= 20; i++ {
		if code := e.post(t, "/webhooks/github", ping, github(ping, "issues", fmt.Sprintf("d-%d", i), githubSecret)); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
	}
	if e.passes() != 0 {
		t.Fatalf("%d passes from one signed body replayed", e.passes())
	}
}
