package tickets

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Jira finds qualifying issues in Jira Cloud. Auth is the Authorization
// header value: "Basic " plus base64 of email:api-token, for a token that
// belongs to the owner. The owner is the token's account, read once from
// /myself, and every issue, found or read again, must be assigned to it.
type Jira struct {
	BaseURL string // such as https://company.atlassian.net, where tickets are linked
	// API is where requests go: BaseURL when empty, or Atlassian's gateway
	// for the site, Gateway(cloudID), which an API token with scopes needs.
	API      string
	Auth     string             // the Authorization header; never logged
	Projects map[string]Project // Jira project key to the repo configs its work belongs to
	Label    string             // the trigger label, such as "AGY"
	HTTP     *http.Client
	owner    string // the token's account ID, once read
}

func (j *Jira) Name() string { return "jira" }

// CloudID is the form of a Jira site's cloud ID.
var CloudID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Gateway is where requests for the site with cloudID go when its token
// has scopes: Atlassian's API gateway, since such a token is refused at the
// site's own address.
func Gateway(cloudID string) string { return "https://api.atlassian.com/ex/jira/" + cloudID }

// SiteCloudID asks the site at base which cloud ID is its own, where
// Atlassian answers anyone, so no credential goes with the question. A
// cloud ID copied from another site would send every request there while
// every link named this one. hc nil is a client of its own.
func SiteCloudID(ctx context.Context, hc *http.Client, base string) (string, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(base, "/")+"/_edge/tenant_info", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := staying(hc).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the site's tenant info: %s", resp.Status)
	}
	var info struct {
		CloudID string `json:"cloudId"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info); err != nil {
		return "", fmt.Errorf("the site's tenant info: %w", err)
	}
	id := strings.ToLower(info.CloudID)
	if !CloudID.MatchString(id) {
		return "", fmt.Errorf("the site's tenant info names no cloud ID")
	}
	return id, nil
}

// staying is hc with every redirect held to the scheme and host it began
// on. Go keeps the Authorization header on a redirect to the same host, or
// one under it, whatever the scheme, so a redirect could otherwise send the
// token over plain http, or to a host the config never named.
func staying(hc *http.Client) *http.Client {
	c := *hc
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("Jira redirected %d times", len(via))
		}
		if from := via[0].URL; req.URL.Scheme != from.Scheme || req.URL.Host != from.Host {
			return fmt.Errorf("Jira redirected the request to %s://%s; set the site to the address Jira answers at", req.URL.Scheme, req.URL.Host)
		}
		return nil
	}
	return &c
}

// ownerID reads the token's account ID, once.
func (j *Jira) ownerID(ctx context.Context) (string, error) {
	if j.owner != "" {
		return j.owner, nil
	}
	var me struct {
		AccountID string `json:"accountId"`
	}
	if err := j.do(ctx, "GET", "/rest/api/3/myself", nil, &me); err != nil {
		return "", fmt.Errorf("read the token's account: %w", err)
	}
	if me.AccountID == "" {
		return "", fmt.Errorf("Jira named no account for the token")
	}
	j.owner = me.AccountID
	return j.owner, nil
}

// Myself says whose the token is, as Jira names them: the connection test
// for setup and the doctor. The name is Jira's, so quote it as text.
func (j *Jira) Myself(ctx context.Context) (string, error) {
	var me struct {
		AccountID   string `json:"accountId"`
		DisplayName string `json:"displayName"`
	}
	if err := j.do(ctx, "GET", "/rest/api/3/myself", nil, &me); err != nil {
		return "", fmt.Errorf("read the token's account: %w", err)
	}
	if me.AccountID == "" {
		return "", fmt.Errorf("Jira named no account for the token")
	}
	if me.DisplayName == "" {
		return me.AccountID, nil
	}
	return me.DisplayName, nil
}

// The issue search returns Jira's own JQL fields; only these are read.
var jiraFields = []string{"summary", "description", "labels", "components", "updated", "project", "status", "assignee"}

type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"` // Atlassian Document Format
		Labels      []string        `json:"labels"`
		Components  []struct {
			Name string `json:"name"`
		} `json:"components"`
		Updated string `json:"updated"`
		Project struct {
			Key string `json:"key"`
		} `json:"project"`
		Status struct {
			StatusCategory struct {
				Key string `json:"key"`
			} `json:"statusCategory"`
		} `json:"status"`
		Assignee *struct {
			AccountID string `json:"accountId"`
		} `json:"assignee"`
	} `json:"fields"`
}

// maxJiraPages bounds a search: the token-based pagination has been seen to
// hand back a token it already gave, and a loop must not run forever.
const maxJiraPages = 20

// Find lists the owner's open issues with the trigger label, in the
// configured projects. The label and project are matched here, not in the
// JQL, so case doesn't matter and the query needs no escaping.
func (j *Jira) Find(ctx context.Context) ([]Ticket, error) {
	owner, err := j.ownerID(ctx)
	if err != nil {
		return nil, err
	}
	var out []Ticket
	seen := map[string]bool{}
	token := ""
	for page := 0; page < maxJiraPages; page++ {
		body := map[string]any{
			"jql":        "assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC",
			"fields":     jiraFields,
			"maxResults": 50,
		}
		if token != "" {
			body["nextPageToken"] = token
		}
		var resp struct {
			Issues        []jiraIssue `json:"issues"`
			NextPageToken string      `json:"nextPageToken"`
			IsLast        bool        `json:"isLast"`
		}
		if err := j.do(ctx, "POST", "/rest/api/3/search/jql", body, &resp); err != nil {
			return nil, fmt.Errorf("search Jira: %w", err)
		}
		for _, is := range resp.Issues {
			if t, ok := j.qualify(is, owner); ok {
				out = append(out, t)
			}
		}
		if resp.IsLast || resp.NextPageToken == "" || seen[resp.NextPageToken] {
			return out, nil
		}
		seen[resp.NextPageToken] = true
		token = resp.NextPageToken
	}
	return out, fmt.Errorf("search Jira: still more results after %d pages", maxJiraPages)
}

var jiraKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}-[0-9]{1,9}$`)

// Get reads one issue by its key.
func (j *Jira) Get(ctx context.Context, key string) (Ticket, bool, error) {
	if !jiraKey.MatchString(key) {
		return Ticket{}, false, fmt.Errorf("%q is not a Jira issue key", key)
	}
	owner, err := j.ownerID(ctx)
	if err != nil {
		return Ticket{}, false, err
	}
	var is jiraIssue
	path := "/rest/api/3/issue/" + key + "?fields=" + url.QueryEscape(strings.Join(jiraFields, ","))
	if err := j.do(ctx, "GET", path, nil, &is); err != nil {
		return Ticket{}, false, fmt.Errorf("read %s: %w", key, err)
	}
	t, ok := j.qualify(is, owner)
	return t, ok, nil
}

// Comment posts text on the issue as plain paragraphs.
func (j *Jira) Comment(ctx context.Context, key, text string) (time.Time, error) {
	if !jiraKey.MatchString(key) {
		return time.Time{}, fmt.Errorf("%q is not a Jira issue key", key)
	}
	var posted struct {
		Created string `json:"created"`
	}
	if err := j.do(ctx, "POST", "/rest/api/3/issue/"+key+"/comment", map[string]any{"body": adfDoc(text)}, &posted); err != nil {
		return time.Time{}, err
	}
	// The comment is posted either way. An unreadable time is no reason to
	// post it again, so it is reported as unknown, the zero time.
	at, _ := jiraTime(posted.Created)
	return at, nil
}

type jiraUser struct {
	AccountID string `json:"accountId"`
}

// jiraCommentPage is how many comments a page asks for.
const jiraCommentPage = 100

// Comments lists the issue's comments since a time, oldest first, reading
// newest first until it passes since.
//
// A comment is the owner's only when the owner's account wrote it and, if
// it was edited, edited it; Jira lets others with the permission edit
// anyone's comment. The orchestrator's own notes are posted with the
// owner's token, so they read as the owner's too.
func (j *Jira) Comments(ctx context.Context, key string, since time.Time) ([]Remark, error) {
	if !jiraKey.MatchString(key) {
		return nil, fmt.Errorf("%q is not a Jira issue key", key)
	}
	owner, err := j.ownerID(ctx)
	if err != nil {
		return nil, err
	}
	var out []Remark
	for page := 0; page < maxCommentPages; page++ {
		var resp struct {
			Total    int `json:"total"`
			Comments []struct {
				Author       *jiraUser       `json:"author"`
				UpdateAuthor *jiraUser       `json:"updateAuthor"`
				Body         json.RawMessage `json:"body"`
				Created      string          `json:"created"`
			} `json:"comments"`
		}
		q := url.Values{"orderBy": {"-created"}, "maxResults": {strconv.Itoa(jiraCommentPage)}, "startAt": {strconv.Itoa(page * jiraCommentPage)}}
		if err := j.do(ctx, "GET", "/rest/api/3/issue/"+key+"/comment?"+q.Encode(), nil, &resp); err != nil {
			return nil, fmt.Errorf("read comments on %s: %w", key, err)
		}
		older := false
		for _, c := range resp.Comments {
			// A time this can't read fails the whole read: skipped, an
			// approval would go unseen, and nothing would say why.
			created, ok := jiraTime(c.Created)
			if !ok {
				return nil, fmt.Errorf("read comments on %s: a comment's time %.40q is unreadable", key, c.Created)
			}
			if created.Before(since) {
				older = true
				continue
			}
			mine := c.Author != nil && c.Author.AccountID == owner && (c.UpdateAuthor == nil || c.UpdateAuthor.AccountID == owner)
			out = append(out, Remark{ByOwner: mine, Body: adfText(c.Body), Created: created})
		}
		last := len(resp.Comments) < jiraCommentPage || (resp.Total > 0 && (page+1)*jiraCommentPage >= resp.Total)
		if older || last {
			slices.Reverse(out)
			return out, nil
		}
	}
	return nil, fmt.Errorf("%s has more than %d comments since %s", key, maxCommentPages*jiraCommentPage, since.UTC().Format(time.RFC3339))
}

// jiraTime reads one of Jira's timestamps, such as 2026-10-13T12:00:00.000-0600,
// or the same without milliseconds, or in RFC 3339.
func jiraTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05.000-0700", "2006-01-02T15:04:05-0700", time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Link adds the pull request as a remote link. The link's global ID is its
// URL, so adding it twice updates it rather than adding a second one.
func (j *Jira) Link(ctx context.Context, key, title, link string) error {
	if !jiraKey.MatchString(key) {
		return fmt.Errorf("%q is not a Jira issue key", key)
	}
	if err := checkPullURL(link); err != nil {
		return err
	}
	body := map[string]any{"globalId": link, "object": map[string]any{"url": link, "title": title}}
	return j.do(ctx, "POST", "/rest/api/3/issue/"+key+"/remotelink", body, nil)
}

// qualify makes a ticket of an issue that qualifies. One in a project of
// several repos that names none of them, or more than one, still
// qualifies, with no repo and Unrouted saying how to name one, so the
// owner hears of it rather than see nothing happen.
func (j *Jira) qualify(is jiraIssue, owner string) (Ticket, bool) {
	p, ok := j.Projects[is.Fields.Project.Key]
	assigned := is.Fields.Assignee != nil && is.Fields.Assignee.AccountID == owner
	if !ok || !assigned || !jiraKey.MatchString(is.Key) || is.Fields.Status.StatusCategory.Key == "done" || !hasLabel(is.Fields.Labels, j.Label) {
		return Ticket{}, false
	}
	components := make([]string, 0, len(is.Fields.Components))
	for _, c := range is.Fields.Components {
		components = append(components, c.Name)
	}
	repo, why := p.Choose(is.Fields.Labels, components)
	updated, _ := jiraTime(is.Fields.Updated)
	t := Ticket{
		Source: "jira", Key: is.Key, URL: strings.TrimSuffix(j.BaseURL, "/") + "/browse/" + is.Key,
		Title: is.Fields.Summary, Body: adfText(is.Fields.Description), Repo: repo,
		Labels: is.Fields.Labels, Updated: updated,
	}
	if repo == "" {
		t.Unrouted = "The agent can't tell which repo this ticket is for: " + why + ". " + p.Guide()
	}
	return t, true
}

// do sends one request. Errors carry the status and the start of the body,
// never the Authorization header.
func (j *Jira) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	base := j.API
	if base == "" {
		base = j.BaseURL
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(base, "/")+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", j.Auth)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := j.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := staying(hc).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		msg := string(b)
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("Jira %s %s: %d: %s", method, strings.SplitN(path, "?", 2)[0], resp.StatusCode, msg)
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// adfText flattens an Atlassian Document Format value to plain text: blocks
// on their own lines, list items with a dash, and mentions and links by
// their text. Code and quotes keep markdown's markers, so quoted or example
// text never reads as what the writer said. Anything it doesn't recognize
// contributes its children, and an attribute or mark of an unexpected type
// is skipped rather than losing the rest.
func adfText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var root adfNode
	if json.Unmarshal(raw, &root) != nil {
		return ""
	}
	var b strings.Builder
	root.write(&b)
	return strings.TrimSpace(blankLines.ReplaceAllString(b.String(), "\n\n"))
}

// blankLines are more than one blank line in a row, which adfText makes one.
var blankLines = regexp.MustCompile(`\n{3,}`)

type adfNode struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Content []adfNode       `json:"content"`
	Attrs   map[string]any  `json:"attrs"`
	Marks   json.RawMessage `json:"marks"`
}

func (n adfNode) attr(name string) string {
	s, _ := n.Attrs[name].(string)
	return s
}

// marked reports whether the node carries a mark, such as code.
func (n adfNode) marked(mark string) bool {
	var marks []struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(n.Marks, &marks)
	for _, m := range marks {
		if m.Type == mark {
			return true
		}
	}
	return false
}

func (n adfNode) write(b *strings.Builder) {
	switch n.Type {
	case "text":
		if n.marked("code") {
			b.WriteString("`" + n.Text + "`")
		} else {
			b.WriteString(n.Text)
		}
		return
	case "codeBlock", "blockquote":
		var inner strings.Builder
		for _, c := range n.Content {
			c.write(&inner)
		}
		text := strings.Trim(inner.String(), "\n")
		if n.Type == "codeBlock" {
			b.WriteString("```\n" + text + "\n```\n")
			return
		}
		for _, line := range strings.Split(text, "\n") {
			b.WriteString("> " + line + "\n")
		}
		return
	case "hardBreak":
		b.WriteString("\n")
		return
	case "mention", "emoji":
		b.WriteString(n.attr("text"))
		return
	case "inlineCard", "blockCard":
		b.WriteString(n.attr("url"))
		return
	case "listItem":
		b.WriteString("- ")
	case "bulletList", "orderedList", "table":
		// A blank line sets a list or table off from the text before it.
		b.WriteString("\n")
	}
	for _, c := range n.Content {
		c.write(b)
	}
	switch n.Type {
	case "paragraph", "heading", "rule":
		b.WriteString("\n")
	}
}

// adfDoc wraps plain text as an ADF document, one paragraph per line.
func adfDoc(text string) map[string]any {
	var paras []map[string]any
	for _, line := range strings.Split(text, "\n") {
		p := map[string]any{"type": "paragraph"}
		if line != "" {
			p["content"] = []map[string]any{{"type": "text", "text": line}}
		}
		paras = append(paras, p)
	}
	return map[string]any{"type": "doc", "version": 1, "content": paras}
}
