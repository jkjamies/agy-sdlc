package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func teamsClient(h http.HandlerFunc) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		h(rec, r)
		return rec.Result(), nil
	})}
}

func TestCheckTeamsURLAcceptsOnlyHTTPSWebhooksAndNeverQuotesTheSecret(t *testing.T) {
	good := "https://default.environment.api.powerplatform.com:443/powerautomate/automations/direct/workflows/abc/triggers/manual/paths/invoke?api-version=1&sig=secret-sig-123"
	got, err := CheckTeamsURL("  " + good + "\n")
	if err != nil || got != good {
		t.Fatalf("CheckTeamsURL() = %q, %v; want %q, nil", got, err, good)
	}
	for _, bad := range []string{
		"",
		"http://example.com/workflows/secret-sig-123",
		"https://",
		"https://example.com",
		"https://example.com/",
		"https://user:secret-sig-123@example.com/workflows/1",
		"https://example.com/workflows/1#secret-sig-123",
		"://secret-sig-123",
	} {
		if _, err := CheckTeamsURL(bad); err == nil {
			t.Errorf("CheckTeamsURL(%q) succeeded", bad)
		} else if strings.Contains(err.Error(), "secret-sig-123") {
			t.Errorf("CheckTeamsURL error %q leaked the secret", err.Error())
		}
	}
}

func TestTeamsPostThreadSendsAnAdaptiveCardWithTheTicketKeyInAttachments(t *testing.T) {
	var body []byte
	var contentType string
	hc := teamsClient(func(w http.ResponseWriter, r *http.Request) {
		contentType = r.Header.Get("Content-Type")
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	})

	tm := Teams{WebhookURL: "https://example.com/workflows/1?sig=my-secret", HTTP: hc}
	err := tm.PostThread(context.Background(), TeamsThread{
		Key:       "KW-42",
		Title:     "Fix the\nbutton",
		Repo:      "kodalitywasm",
		State:     "queued",
		Reason:    "handed to the worker",
		TicketURL: "https://acme.atlassian.net/browse/KW-42",
		PR:        17,
		PRURL:     "https://github.com/o/r/pull/17",
	})
	if err != nil {
		t.Fatalf("PostThread() = %v", err)
	}
	if contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", contentType)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	attachments, ok := payload["attachments"].([]any)
	if !ok || len(attachments) != 1 {
		t.Fatalf("attachments = %#v; must be non-null so the workflow takes its False branch", payload["attachments"])
	}
	rawAttachments, _ := json.Marshal(attachments)
	if !strings.Contains(string(rawAttachments), "KW-42") || !strings.Contains(string(rawAttachments), "Fix the button") || !strings.Contains(string(rawAttachments), "PR #17") {
		t.Fatalf("attachments = %s", rawAttachments)
	}
}

func TestTeamsPostReplyLeavesAttachmentsNullAndEscapesHTML(t *testing.T) {
	var body []byte
	hc := teamsClient(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
	})

	tm := Teams{WebhookURL: "https://example.com/workflows/1", HTTP: hc}
	err := tm.PostReply(context.Background(), TeamsReply{
		Key:    "KW-42",
		State:  "published",
		Reason: "pushed <script>alert(1)</script>",
		PR:     17,
		PRURL:  "https://github.com/o/r/pull/17",
	})
	if err != nil {
		t.Fatalf("PostReply() = %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if _, hasAttachments := payload["attachments"]; hasAttachments {
		t.Fatalf("payload = %s; attachments must be absent so the workflow takes its True branch", body)
	}
	if payload["ticket_key"] != "KW-42" {
		t.Fatalf("ticket_key = %v, want KW-42", payload["ticket_key"])
	}
	msg, _ := payload["message"].(string)
	if strings.Contains(msg, "<script>") || !strings.Contains(msg, "<b>published</b>") || !strings.Contains(msg, `<a href="https://github.com/o/r/pull/17">PR #17</a>`) {
		t.Fatalf("message = %q", msg)
	}
}

func TestTeamsRedactsSecretsAndRefusesRedirectsAndScrubsErrors(t *testing.T) {
	var body []byte
	hc := teamsClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "https://evil.example.com/steal", http.StatusFound)
		case "/fail":
			w.WriteHeader(http.StatusBadGateway)
		default:
			body, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
		}
	})

	token := "ghp_" + strings.Repeat("a", 36)
	tm := Teams{WebhookURL: "https://example.com/ok?sig=super-secret-sig", HTTP: hc}
	if err := tm.PostReply(context.Background(), TeamsReply{Key: "KW-1", State: "waiting", Reason: "leaked " + token}); err != nil {
		t.Fatalf("PostReply() = %v", err)
	}
	if strings.Contains(string(body), token) || !strings.Contains(string(body), "[redacted: GitHub token]") {
		t.Fatalf("body = %s; want the token redacted", body)
	}
	if err := tm.Test(context.Background()); err != nil {
		t.Fatalf("Test() = %v", err)
	}
	if err := tm.PostThread(context.Background(), TeamsThread{}); err == nil {
		t.Fatal("PostThread with no key succeeded")
	}
	if err := tm.PostReply(context.Background(), TeamsReply{}); err == nil {
		t.Fatal("PostReply with no key succeeded")
	}

	redir := Teams{WebhookURL: "https://example.com/redirect?sig=super-secret-sig", HTTP: hc}
	if err := redir.Test(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 302") || strings.Contains(err.Error(), "super-secret-sig") {
		t.Fatalf("redirect Test() = %v; want HTTP 302 without the secret URL", err)
	}

	bad := Teams{WebhookURL: "https://example.com/fail?sig=super-secret-sig", HTTP: hc}
	if err := bad.Test(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 502") || strings.Contains(err.Error(), "super-secret-sig") {
		t.Fatalf("fail Test() = %v; want HTTP 502 without the secret URL", err)
	}

	// A transport error from net/http wraps the request URL in *url.Error;
	// scrubURL must strip it so the webhook signature never reaches a log
	// or record history.
	down := Teams{
		WebhookURL: "https://example.com/ok?sig=super-secret-sig",
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, errors.New("dial failed for " + r.URL.String())
		})},
	}
	if err := down.Test(context.Background()); err == nil || strings.Contains(err.Error(), "super-secret-sig") {
		t.Fatalf("transport error Test() = %v; must not contain the webhook signature", err)
	}
}
