package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Teams posts a ticket's root card and its updates to a Microsoft Teams
// channel through a Power Automate workflow webhook.
type Teams struct {
	// WebhookURL is the Power Automate workflow's trigger URL.
	WebhookURL string
	// HTTP sends the requests; nil uses a client that refuses redirects.
	HTTP *http.Client
	// Timeout bounds each post; 0 or less for defaultTimeout.
	Timeout time.Duration
}

// TeamsThread is the root Adaptive Card posted when the orchestrator picks
// up a ticket. Its JSON has attachments set, so the workflow's
// "Attachments is null" condition takes its False branch and posts a new
// conversation in the channel.
type TeamsThread struct {
	Key       string
	Title     string
	Repo      string
	State     string
	Reason    string
	TicketURL string
	PR        int
	PRURL     string
}

// TeamsReply is a reply posted under the ticket's thread when its state
// changes. Its JSON leaves attachments out, so the workflow's
// "Attachments is null" condition takes its True branch, finds the root
// card whose attachments hold Key, and replies to it.
type TeamsReply struct {
	Key    string
	State  string
	Reason string
	PR     int
	PRURL  string
}

// CheckTeamsURL returns raw trimmed, once it is an https URL with a host, a
// path, no user or password, and no fragment. Its error never quotes raw,
// which carries the workflow's signature in its query string.
func CheckTeamsURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	parsed, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.Path == "" || parsed.Path == "/" || parsed.User != nil || parsed.Fragment != "" {
		return "", errors.New("the Teams webhook URL must be https, with a host and path, and no user, password or #fragment")
	}
	parsed.Scheme = "https"
	return parsed.String(), nil
}

type adaptiveMessage struct {
	Type        string               `json:"type"`
	Attachments []adaptiveAttachment `json:"attachments"`
}

type adaptiveAttachment struct {
	ContentType string       `json:"contentType"`
	Content     adaptiveCard `json:"content"`
}

type adaptiveCard struct {
	Schema  string           `json:"$schema"`
	Type    string           `json:"type"`
	Version string           `json:"version"`
	Body    []map[string]any `json:"body"`
	Actions []adaptiveAction `json:"actions,omitempty"`
}

type adaptiveAction struct {
	Type  string `json:"type"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

type adaptiveFact struct {
	Title string `json:"title"`
	Value string `json:"value"`
}

type teamsReplyPayload struct {
	TicketKey string `json:"ticket_key"`
	Message   string `json:"message"`
}

// PostThread posts th as a new Adaptive Card conversation in the Teams
// channel.
func (t Teams) PostThread(ctx context.Context, th TeamsThread) error {
	key := safeText(th.Key, maxSubtitle)
	if key == "" {
		return errors.New("a Teams thread needs a ticket key")
	}
	title := safeText(th.Title, maxMessage)
	repo := safeText(th.Repo, maxSubtitle)
	state := safeText(th.State, maxSubtitle)
	reason := safeText(th.Reason, maxMessage)
	heading := key
	if title != "" {
		heading = key + " · " + title
	}
	facts := []adaptiveFact{{Title: "Ticket", Value: key}}
	if repo != "" {
		facts = append(facts, adaptiveFact{Title: "Repo", Value: repo})
	}
	if state != "" {
		facts = append(facts, adaptiveFact{Title: "State", Value: state})
	}
	if th.PR > 0 {
		facts = append(facts, adaptiveFact{Title: "PR", Value: fmt.Sprintf("#%d", th.PR)})
	}
	body := []map[string]any{
		{"type": "TextBlock", "text": heading, "weight": "Bolder", "size": "Medium", "wrap": true},
		{"type": "FactSet", "facts": facts},
	}
	if reason != "" {
		body = append(body, map[string]any{"type": "TextBlock", "text": reason, "wrap": true, "spacing": "Small"})
	}
	var actions []adaptiveAction
	if link, ok := cleanLink(th.TicketURL); ok {
		actions = append(actions, adaptiveAction{Type: "Action.OpenUrl", Title: "Ticket", URL: link})
	}
	if link, ok := cleanLink(th.PRURL); ok {
		label := "Pull request"
		if th.PR > 0 {
			label = fmt.Sprintf("PR #%d", th.PR)
		}
		actions = append(actions, adaptiveAction{Type: "Action.OpenUrl", Title: label, URL: link})
	}
	return t.post(ctx, cardMessage(body, actions))
}

// PostReply posts r as a reply under its ticket's thread in the Teams
// channel.
func (t Teams) PostReply(ctx context.Context, r TeamsReply) error {
	key := safeText(r.Key, maxSubtitle)
	if key == "" {
		return errors.New("a Teams reply needs a ticket key")
	}
	state := html.EscapeString(safeText(r.State, maxSubtitle))
	reason := html.EscapeString(safeText(r.Reason, maxMessage))
	msg := ""
	if state != "" {
		msg = "<b>" + state + "</b>"
	}
	if reason != "" && msg != "" {
		msg += " — " + reason
	} else if reason != "" {
		msg = reason
	}
	if link, ok := cleanLink(r.PRURL); ok {
		label := "Pull request"
		if r.PR > 0 {
			label = fmt.Sprintf("PR #%d", r.PR)
		}
		if msg != "" {
			msg += " · "
		}
		msg += fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(link), label)
	}
	if msg == "" {
		msg = html.EscapeString(key)
	}
	return t.post(ctx, teamsReplyPayload{TicketKey: key, Message: msg})
}

// Test posts a test Adaptive Card to the Teams channel, so setup can check
// the workflow before saving its URL.
func (t Teams) Test(ctx context.Context) error {
	body := []map[string]any{
		{"type": "TextBlock", "text": Title + " · A test from setup", "weight": "Bolder", "size": "Medium", "wrap": true},
		{"type": "TextBlock", "text": "New tickets open a thread here, and each state change replies to it.", "wrap": true, "spacing": "Small"},
	}
	return t.post(ctx, cardMessage(body, nil))
}

func cardMessage(body []map[string]any, actions []adaptiveAction) adaptiveMessage {
	return adaptiveMessage{
		Type: "message",
		Attachments: []adaptiveAttachment{{
			ContentType: "application/vnd.microsoft.card.adaptive",
			Content: adaptiveCard{
				Schema:  "http://adaptivecards.io/schemas/adaptive-card.json",
				Type:    "AdaptiveCard",
				Version: "1.4",
				Body:    body,
				Actions: actions,
			},
		}},
	}
}

func (t Teams) post(ctx context.Context, payload any) error {
	target, err := CheckTeamsURL(t.WebhookURL)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if found := secretscan.Found(string(raw)); len(found) > 0 {
		return fmt.Errorf("refusing to post to Teams: payload matches %s", strings.Join(found, ", "))
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return errors.New("build the Teams request")
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: noRedirect}
	if t.HTTP != nil {
		client = *t.HTTP
		if client.CheckRedirect == nil {
			client.CheckRedirect = noRedirect
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("post to Teams: %w", scrubURL(err, target, t.WebhookURL))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Teams webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func noRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func scrubURL(err error, urls ...string) error {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		err = uerr.Err
	}
	msg := err.Error()
	for _, u := range urls {
		if u = strings.TrimSpace(u); u != "" {
			msg = strings.ReplaceAll(msg, u, "<webhook>")
		}
	}
	return errors.New(msg)
}

func safeText(s string, limit int) string {
	cleaned := clean(s, limit)
	if found := secretscan.Found(cleaned); len(found) > 0 {
		return "[redacted: " + strings.Join(found, ", ") + "]"
	}
	return cleaned
}

func cleanLink(raw string) (string, bool) {
	link, ok := safeLink(raw)
	if !ok || len(secretscan.Found(link)) > 0 {
		return "", false
	}
	return link, true
}
