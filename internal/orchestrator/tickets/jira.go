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

	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Jira finds qualifying issues in Jira Cloud. Auth is the Authorization
// header value: "Basic " plus base64 of email:api-token, for a token that
// belongs to the owner. The owner is the token's account, read once from
// /myself, and every issue, found or read again, must be assigned to it.
type Jira struct {
	BaseURL string // such as https://company.atlassian.net, where tickets are linked
	// API is where requests go: BaseURL when empty, or Atlassian's gateway
	// for the site, Gateway(cloudID), which an API token with scopes needs.
	API        string
	Auth       string   // the Authorization header; never logged
	Projects   []string // Jira project keys whose tickets qualify, such as ["PROJ", "KW"]
	Repos      []string // the active repository names for component matching, single-repo fallback, and RepoGuide
	KnownRepos []string // all configured repository names for explicit repo: labels; Repos when empty
	Label      string   // the trigger label, such as "AGY"
	HTTP       *http.Client
	owner      string // the token's account ID, once read
}

func (j *Jira) Name() string { return task.SourceJira }

// TriggerLabel reports the trigger label configured on this Jira source.
func (j *Jira) TriggerLabel() string { return strings.TrimSpace(j.Label) }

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

// JiraProject is a Jira project the credentials can reach.
type JiraProject struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

var jiraProjectKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}$`)

const jiraProjectPage = 100

func addDiscoveredProject(seen map[string]int, out *[]JiraProject, rawKey, rawName string) {
	key := strings.ToUpper(strings.TrimSpace(rawKey))
	name := strings.TrimSpace(rawName)
	if !jiraProjectKey.MatchString(key) {
		return
	}
	if idx, ok := seen[key]; ok {
		if (*out)[idx].Name == "" && name != "" {
			(*out)[idx].Name = name
		}
		return
	}
	seen[key] = len(*out)
	*out = append(*out, JiraProject{Key: key, Name: name})
}

// Project reads one Jira project's key and name by its key.
func (j *Jira) Project(ctx context.Context, key string) (JiraProject, error) {
	k := strings.ToUpper(strings.TrimSpace(key))
	if !jiraProjectKey.MatchString(k) {
		return JiraProject{}, fmt.Errorf("%q is not a Jira project key", key)
	}
	var p JiraProject
	if err := j.do(ctx, "GET", "/rest/api/3/project/"+url.PathEscape(k), nil, &p); err != nil {
		return JiraProject{}, fmt.Errorf("read Jira project %s: %w", k, err)
	}
	gotKey := strings.ToUpper(strings.TrimSpace(p.Key))
	if !jiraProjectKey.MatchString(gotKey) {
		gotKey = k
	}
	return JiraProject{Key: gotKey, Name: strings.TrimSpace(p.Name)}, nil
}

// ListProjects lists the Jira projects where the token's account has
// activity (as assignee, reporter or creator) or recently viewed projects,
// sorted by Key.
func (j *Jira) ListProjects(ctx context.Context) ([]JiraProject, error) {
	seen := map[string]int{}
	seenTokens := map[string]bool{}
	var out []JiraProject
	token := ""
	for page := 0; page < maxJiraPages; page++ {
		body := map[string]any{
			"jql":        "assignee = currentUser() OR reporter = currentUser() OR creator = currentUser() ORDER BY updated DESC",
			"fields":     []string{"project"},
			"maxResults": jiraProjectPage,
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
			return nil, fmt.Errorf("list Jira projects: %w", err)
		}
		for _, is := range resp.Issues {
			addDiscoveredProject(seen, &out, is.Fields.Project.Key, is.Fields.Project.Name)
		}
		if resp.IsLast || resp.NextPageToken == "" || seenTokens[resp.NextPageToken] {
			break
		}
		seenTokens[resp.NextPageToken] = true
		token = resp.NextPageToken
	}
	var recent []JiraProject
	if err := j.do(ctx, "GET", "/rest/api/3/project/recent", nil, &recent); err == nil {
		for _, p := range recent {
			addDiscoveredProject(seen, &out, p.Key, p.Name)
		}
	}
	slices.SortFunc(out, func(a, b JiraProject) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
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
			Key  string `json:"key"`
			Name string `json:"name"`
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

// IntakeEnabled reports whether Jira has at least one configured project to
// scan for new tickets.
func (j *Jira) IntakeEnabled() bool {
	return j != nil && len(j.Projects) > 0
}

// Find lists the owner's open issues with the trigger label, in the
// configured projects. The label and project are matched here, not in the
// JQL, so case doesn't matter and the query needs no escaping.
func (j *Jira) Find(ctx context.Context) ([]Ticket, error) {
	if len(j.Projects) == 0 {
		return nil, nil
	}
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
		if resp.IsLast || resp.NextPageToken == "" {
			return out, nil
		}
		if seen[resp.NextPageToken] {
			return out, fmt.Errorf("search Jira: repeated pagination token")
		}
		seen[resp.NextPageToken] = true
		token = resp.NextPageToken
	}
	return out, fmt.Errorf("search Jira: still more results after %d pages", maxJiraPages)
}

var jiraKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,19}-[0-9]{1,9}$`)

// ADFLink is a link mark or card URL extracted from an Atlassian Document Format node.
type ADFLink struct {
	Text string
	URL  string
}

// ADFMedia records one media node extracted from an Atlassian Document Format tree.
type ADFMedia struct {
	ID  string
	Alt string
}

// JiraAttachment is metadata for an attachment on a Jira issue.
type JiraAttachment struct {
	ID         string
	Filename   string
	MIME       string
	Size       int64
	ContentURL string
	Created    time.Time
}

// JiraRemoteLink is a remote link attached to a Jira issue.
type JiraRemoteLink struct {
	URL          string
	Title        string
	Relationship string
}

// JiraLinkedIssue is a parent or linked Jira issue fetched during native hydration.
type JiraLinkedIssue struct {
	Key         string
	Relation    string
	Summary     string
	Status      string
	URL         string
	Description string
	Links       []ADFLink
	Comments    []Remark
}

// JiraHydrateData holds all deterministic native context fetched for one Jira issue.
type JiraHydrateData struct {
	DescriptionLinks []ADFLink
	MediaIDs         []string
	MediaRefs        []ADFMedia
	Comments         []Remark
	CommentLinks     []ADFLink
	Attachments      []JiraAttachment
	Parent           *JiraLinkedIssue
	LinkedIssues     []JiraLinkedIssue
	RemoteLinks      []JiraRemoteLink
	Warnings         []string
}

type jiraHydrateIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Updated     string          `json:"updated"`
		Status      struct {
			Name string `json:"name"`
		} `json:"status"`
		Comment struct {
			Comments []struct {
				Author       *jiraUser       `json:"author"`
				UpdateAuthor *jiraUser       `json:"updateAuthor"`
				Body         json.RawMessage `json:"body"`
				Created      string          `json:"created"`
			} `json:"comments"`
		} `json:"comment"`
		Attachment []struct {
			ID       string `json:"id"`
			Filename string `json:"filename"`
			MimeType string `json:"mimeType"`
			Size     int64  `json:"size"`
			Content  string `json:"content"`
			Created  string `json:"created"`
		} `json:"attachment"`
		Parent *struct {
			Key string `json:"key"`
		} `json:"parent"`
		IssueLinks []struct {
			Type struct {
				Name    string `json:"name"`
				Inward  string `json:"inward"`
				Outward string `json:"outward"`
			} `json:"type"`
			InwardIssue *struct {
				Key string `json:"key"`
			} `json:"inwardIssue"`
			OutwardIssue *struct {
				Key string `json:"key"`
			} `json:"outwardIssue"`
		} `json:"issuelinks"`
	} `json:"fields"`
}

const (
	maxJiraLinkedIssues   = 10
	maxJiraLinkedComments = 5
)

// HydrateData reads comments, ADF links/media, attachments, parent, linked issues,
// and remote links for one Jira issue. Linked-issue and remote-link fetches degrade
// gracefully into Warnings rather than failing the whole hydration pass.
func (j *Jira) HydrateData(ctx context.Context, key string) (JiraHydrateData, error) {
	if !jiraKey.MatchString(key) {
		return JiraHydrateData{}, fmt.Errorf("%q is not a Jira issue key", key)
	}
	var is jiraHydrateIssue
	fields := "summary,description,attachment,issuelinks,parent,updated,status"
	if err := j.do(ctx, "GET", "/rest/api/3/issue/"+key+"?fields="+url.QueryEscape(fields), nil, &is); err != nil {
		return JiraHydrateData{}, fmt.Errorf("hydrate %s: %w", key, err)
	}
	_, descLinks, mediaRefs := adfExtractMedia(is.Fields.Description)
	mediaIDs := make([]string, 0, len(mediaRefs))
	for _, mr := range mediaRefs {
		if mr.ID != "" {
			mediaIDs = append(mediaIDs, mr.ID)
		}
	}
	out := JiraHydrateData{
		DescriptionLinks: descLinks,
		MediaIDs:         mediaIDs,
		MediaRefs:        mediaRefs,
	}
	for _, att := range is.Fields.Attachment {
		created, _ := jiraTime(att.Created)
		out.Attachments = append(out.Attachments, JiraAttachment{
			ID:         att.ID,
			Filename:   att.Filename,
			MIME:       att.MimeType,
			Size:       att.Size,
			ContentURL: att.Content,
			Created:    created,
		})
	}
	if comments, clinks, err := j.commentsWithLinks(ctx, key, time.Time{}); err != nil {
		out.Warnings = append(out.Warnings, "jira comments: "+err.Error())
	} else {
		out.Comments = comments
		out.CommentLinks = clinks
	}
	if rlinks, err := j.remoteLinks(ctx, key); err != nil {
		out.Warnings = append(out.Warnings, "jira remote links: "+err.Error())
	} else {
		out.RemoteLinks = rlinks
	}
	seen := map[string]bool{strings.ToUpper(key): true}
	if is.Fields.Parent != nil && jiraKey.MatchString(is.Fields.Parent.Key) {
		pk := is.Fields.Parent.Key
		seen[strings.ToUpper(pk)] = true
		if parent, err := j.fetchLinkedIssue(ctx, pk, "parent"); err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("jira parent %s: %v", pk, err))
		} else {
			out.Parent = &parent
		}
	}
	for _, il := range is.Fields.IssueLinks {
		if len(out.LinkedIssues) >= maxJiraLinkedIssues {
			break
		}
		var lk, rel string
		if il.OutwardIssue != nil && jiraKey.MatchString(il.OutwardIssue.Key) {
			lk = il.OutwardIssue.Key
			rel = cmpOr(il.Type.Outward, il.Type.Name, "relates to")
		} else if il.InwardIssue != nil && jiraKey.MatchString(il.InwardIssue.Key) {
			lk = il.InwardIssue.Key
			rel = cmpOr(il.Type.Inward, il.Type.Name, "relates to")
		}
		if lk == "" || seen[strings.ToUpper(lk)] {
			continue
		}
		seen[strings.ToUpper(lk)] = true
		linked, err := j.fetchLinkedIssue(ctx, lk, rel)
		if err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("jira linked issue %s: %v", lk, err))
			continue
		}
		out.LinkedIssues = append(out.LinkedIssues, linked)
	}
	return out, nil
}

func cmpOr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func (j *Jira) fetchLinkedIssue(ctx context.Context, key, relation string) (JiraLinkedIssue, error) {
	var is jiraHydrateIssue
	fields := "summary,description,status,comment"
	if err := j.do(ctx, "GET", "/rest/api/3/issue/"+key+"?fields="+url.QueryEscape(fields), nil, &is); err != nil {
		return JiraLinkedIssue{}, err
	}
	desc, links, _ := adfExtract(is.Fields.Description)
	rawComments := is.Fields.Comment.Comments
	if len(rawComments) > maxJiraLinkedComments {
		rawComments = rawComments[len(rawComments)-maxJiraLinkedComments:]
	}
	var comments []Remark
	for _, c := range rawComments {
		body, cLinks, _ := adfExtract(c.Body)
		if strings.TrimSpace(body) == "" {
			continue
		}
		created, _ := jiraTime(c.Created)
		mine := j.owner != "" && c.Author != nil && c.Author.AccountID == j.owner && (c.UpdateAuthor == nil || c.UpdateAuthor.AccountID == j.owner)
		comments = append(comments, Remark{ByOwner: mine, Body: body, Created: created})
		links = append(links, cLinks...)
	}
	return JiraLinkedIssue{
		Key:         key,
		Relation:    relation,
		Summary:     is.Fields.Summary,
		Status:      is.Fields.Status.Name,
		URL:         strings.TrimSuffix(j.BaseURL, "/") + "/browse/" + key,
		Description: desc,
		Links:       links,
		Comments:    comments,
	}, nil
}

func (j *Jira) remoteLinks(ctx context.Context, key string) ([]JiraRemoteLink, error) {
	var raw []struct {
		Relationship string `json:"relationship"`
		Object       struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"object"`
	}
	if err := j.do(ctx, "GET", "/rest/api/3/issue/"+key+"/remotelink", nil, &raw); err != nil {
		return nil, err
	}
	var out []JiraRemoteLink
	for _, r := range raw {
		if strings.TrimSpace(r.Object.URL) == "" {
			continue
		}
		out = append(out, JiraRemoteLink{
			URL:          strings.TrimSpace(r.Object.URL),
			Title:        strings.TrimSpace(r.Object.Title),
			Relationship: strings.TrimSpace(r.Relationship),
		})
	}
	return out, nil
}

// DownloadAttachment streams a Jira attachment from contentURL into dst up to maxBytes.
// Cross-host redirects (such as Atlassian CDN/S3) are followed over HTTPS only, with
// the Jira Authorization header stripped before leaving the Jira host.
func (j *Jira) DownloadAttachment(ctx context.Context, contentURL string, dst io.Writer, maxBytes int64) (int64, error) {
	target, err := j.attachmentRequestURL(contentURL)
	if err != nil {
		return 0, err
	}
	if maxBytes <= 0 {
		maxBytes = 50 << 20
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", j.Auth)
	hc := j.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	client := *hc
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("Jira attachment redirected %d times", len(via))
		}
		origin := via[0].URL
		if next.URL.Scheme != origin.Scheme || next.URL.Host != origin.Host {
			next.Header.Del("Authorization")
			if !strings.EqualFold(next.URL.Scheme, "https") {
				return fmt.Errorf("Jira attachment redirected to non-https scheme %s", next.URL.Scheme)
			}
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("download Jira attachment: %s", resp.Status)
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return n, err
	}
	if n > maxBytes {
		return n, fmt.Errorf("Jira attachment exceeds %d bytes", maxBytes)
	}
	return n, nil
}

func (j *Jira) attachmentRequestURL(contentURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(contentURL))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid Jira attachment URL %q", contentURL)
	}
	allowed := false
	for _, base := range []string{j.BaseURL, j.API} {
		if base == "" {
			continue
		}
		bu, berr := url.Parse(base)
		if berr == nil && bu.Host != "" && strings.EqualFold(u.Scheme, bu.Scheme) && strings.EqualFold(u.Host, bu.Host) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("Jira attachment URL host %q does not match configured site", u.Host)
	}
	if j.API != "" && j.BaseURL != "" {
		bu, berr := url.Parse(j.BaseURL)
		au, aerr := url.Parse(j.API)
		if berr == nil && aerr == nil && strings.EqualFold(u.Host, bu.Host) && strings.HasPrefix(u.Path, "/rest/api/") {
			u.Scheme = au.Scheme
			u.Host = au.Host
			u.Path = strings.TrimSuffix(au.Path, "/") + u.Path
		}
	}
	return u.String(), nil
}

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
	out, _, err := j.commentsWithLinks(ctx, key, since)
	return out, err
}

func (j *Jira) commentsWithLinks(ctx context.Context, key string, since time.Time) ([]Remark, []ADFLink, error) {
	if !jiraKey.MatchString(key) {
		return nil, nil, fmt.Errorf("%q is not a Jira issue key", key)
	}
	owner, err := j.ownerID(ctx)
	if err != nil {
		return nil, nil, err
	}
	var out []Remark
	var links []ADFLink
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
			return nil, nil, fmt.Errorf("read comments on %s: %w", key, err)
		}
		older := false
		for _, c := range resp.Comments {
			// A time this can't read fails the whole read: skipped, an
			// approval would go unseen, and nothing would say why.
			created, ok := jiraTime(c.Created)
			if !ok {
				return nil, nil, fmt.Errorf("read comments on %s: a comment's time %.40q is unreadable", key, c.Created)
			}
			if created.Before(since) {
				older = true
				continue
			}
			mine := c.Author != nil && c.Author.AccountID == owner && (c.UpdateAuthor == nil || c.UpdateAuthor.AccountID == owner)
			body, cLinks, _ := adfExtract(c.Body)
			out = append(out, Remark{ByOwner: mine, Body: body, Created: created})
			links = append(links, cLinks...)
		}
		last := len(resp.Comments) < jiraCommentPage || (resp.Total > 0 && (page+1)*jiraCommentPage >= resp.Total)
		if older || last {
			slices.Reverse(out)
			return out, links, nil
		}
	}
	return nil, nil, fmt.Errorf("%s has more than %d comments since %s", key, maxCommentPages*jiraCommentPage, since.UTC().Format(time.RFC3339))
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

// Unlabel removes the trigger label from the issue, treating a missing or
// already-unlabeled issue as a clean no-op.
func (j *Jira) Unlabel(ctx context.Context, key string) error {
	_, err := j.unlabel(ctx, key, j.Label)
	return err
}

// UnlabelRepo removes the repo:<repo> label from the issue, reporting whether
// a matching label was removed.
func (j *Jira) UnlabelRepo(ctx context.Context, key, repo string) (bool, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return false, nil
	}
	return j.unlabel(ctx, key, "repo:"+repo)
}

func (j *Jira) unlabel(ctx context.Context, key, target string) (bool, error) {
	if !jiraKey.MatchString(key) {
		return false, unlabelPreWriteError{fmt.Errorf("%q is not a Jira issue key", key)}
	}
	if strings.TrimSpace(target) == "" {
		return false, nil
	}
	var issue struct {
		Fields struct {
			Labels []string `json:"labels"`
		} `json:"fields"`
	}
	if err := j.do(ctx, http.MethodGet, "/rest/api/3/issue/"+key+"?fields=labels", nil, &issue); err != nil {
		if isHTTPNotFound(err) {
			return false, nil
		}
		return false, unlabelPreWriteError{fmt.Errorf("read %s labels: %w", key, err)}
	}
	matches := matchingLabels(issue.Fields.Labels, target)
	if len(matches) == 0 {
		return false, nil
	}
	ops := make([]map[string]string, 0, len(matches))
	for _, name := range matches {
		ops = append(ops, map[string]string{"remove": name})
	}
	body := map[string]any{"update": map[string]any{"labels": ops}}
	if err := j.do(ctx, http.MethodPut, "/rest/api/3/issue/"+key, body, nil); err != nil {
		if isHTTPNotFound(err) {
			return false, nil
		}
		wrapped := fmt.Errorf("remove label on %s: %w", key, err)
		if UnlabelRejectedBeforeChange(err) {
			return false, unlabelPreWriteError{wrapped}
		}
		return false, wrapped
	}
	return true, nil
}

// qualify makes a ticket of an issue that qualifies. When several repos are
// configured and the ticket names none of them, or names an unknown repo, it
// still qualifies with no repo and Unrouted saying how to name one, so triage
// can infer the repo or the owner hears of it rather than see nothing happen.
func (j *Jira) qualify(is jiraIssue, owner string) (Ticket, bool) {
	ok := len(j.Projects) == 0 || slices.ContainsFunc(j.Projects, func(p string) bool {
		return strings.EqualFold(strings.TrimSpace(p), is.Fields.Project.Key)
	})
	assigned := is.Fields.Assignee != nil && is.Fields.Assignee.AccountID == owner
	if !ok || !assigned || !jiraKey.MatchString(is.Key) || is.Fields.Status.StatusCategory.Key == "done" || !hasLabel(is.Fields.Labels, j.Label) {
		return Ticket{}, false
	}
	components := make([]string, 0, len(is.Fields.Components))
	for _, c := range is.Fields.Components {
		components = append(components, c.Name)
	}
	repos, why := ChooseReposWithKnown(j.Repos, j.KnownRepos, is.Fields.Labels, components)
	var repo string
	if len(repos) > 0 {
		repo = repos[0]
	}
	updated, _ := jiraTime(is.Fields.Updated)
	t := Ticket{
		Source: task.SourceJira, Key: is.Key, URL: strings.TrimSuffix(j.BaseURL, "/") + "/browse/" + is.Key,
		Title: is.Fields.Summary, Body: adfText(is.Fields.Description), Repo: repo, Repos: repos,
		Components: components, Labels: is.Fields.Labels, Updated: updated,
	}
	if repo == "" {
		t.Unrouted = "The agent can't tell which repo this ticket is for: " + why + ". " + RepoGuide(j.Repos)
		t.Unrouted = strings.TrimSpace(t.Unrouted)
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
			return unlabelPreWriteError{err}
		}
		r = bytes.NewReader(b)
	}
	base := j.API
	if base == "" {
		base = j.BaseURL
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(base, "/")+path, r)
	if err != nil {
		return unlabelPreWriteError{err}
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
		return &jiraStatusError{
			method: method,
			path:   strings.SplitN(path, "?", 2)[0],
			status: resp.StatusCode,
			msg:    msg,
		}
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

type jiraStatusError struct {
	method string
	path   string
	status int
	msg    string
}

func (e *jiraStatusError) Error() string {
	return fmt.Sprintf("Jira %s %s: %d: %s", e.method, e.path, e.status, e.msg)
}

func (e *jiraStatusError) HTTPStatus() int { return e.status }

// adfText flattens an Atlassian Document Format value to plain text: blocks
// on their own lines, list items with a dash, and mentions and links by
// their text. Code and quotes keep markdown's markers, so quoted or example
// text never reads as what the writer said. Anything it doesn't recognize
// contributes its children, and an attribute or mark of an unexpected type
// is skipped rather than losing the rest.
func adfText(raw json.RawMessage) string {
	text, _, _ := adfExtract(raw)
	return text
}

func adfExtract(raw json.RawMessage) (string, []ADFLink, []string) {
	text, links, media := adfExtractMedia(raw)
	if len(media) == 0 {
		return text, links, nil
	}
	ids := make([]string, 0, len(media))
	for _, m := range media {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return text, links, ids
}

func adfExtractMedia(raw json.RawMessage) (string, []ADFLink, []ADFMedia) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil, nil
	}
	var root adfNode
	if json.Unmarshal(raw, &root) != nil {
		return "", nil, nil
	}
	var b strings.Builder
	var links []ADFLink
	var media []ADFMedia
	root.writeWith(&b, &links, &media)
	return strings.TrimSpace(blankLines.ReplaceAllString(b.String(), "\n\n")), links, media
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

func (n adfNode) linkHref() string {
	var marks []struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	}
	_ = json.Unmarshal(n.Marks, &marks)
	for _, m := range marks {
		if m.Type == "link" {
			if href, _ := m.Attrs["href"].(string); strings.TrimSpace(href) != "" {
				return strings.TrimSpace(href)
			}
		}
	}
	return ""
}

func (n adfNode) writeWith(b *strings.Builder, links *[]ADFLink, media *[]ADFMedia) {
	switch n.Type {
	case "text":
		href := n.linkHref()
		if href != "" && links != nil {
			*links = append(*links, ADFLink{Text: n.Text, URL: href})
		}
		if n.marked("code") {
			b.WriteString("`" + n.Text + "`")
		} else if href != "" && !strings.Contains(n.Text, href) {
			b.WriteString(n.Text + " (" + href + ")")
		} else {
			b.WriteString(n.Text)
		}
		return
	case "codeBlock", "blockquote":
		var inner strings.Builder
		for _, c := range n.Content {
			c.writeWith(&inner, links, media)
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
		u := strings.TrimSpace(n.attr("url"))
		if u != "" && links != nil {
			*links = append(*links, ADFLink{URL: u})
		}
		b.WriteString(u)
		return
	case "media":
		id := strings.TrimSpace(n.attr("id"))
		alt := strings.TrimSpace(n.attr("alt"))
		if (id != "" || alt != "") && media != nil {
			*media = append(*media, ADFMedia{ID: id, Alt: alt})
		}
		if alt != "" {
			b.WriteString("[" + alt + "]")
		}
		return
	case "listItem":
		b.WriteString("- ")
	case "bulletList", "orderedList", "table":
		// A blank line sets a list or table off from the text before it.
		b.WriteString("\n")
	}
	for _, c := range n.Content {
		c.writeWith(b, links, media)
	}
	switch n.Type {
	case "paragraph", "heading", "rule":
		b.WriteString("\n")
	}
}

var pullURLSpan = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+`)

// adfDoc wraps plain text as an ADF document, converting closed fenced code
// blocks into ADF codeBlock nodes and rendering other lines as paragraphs. Pull
// request URLs on github.com outside code fences carry an ADF link mark so
// they are clickable in Jira while quoted text inside fences stays plain.
func adfDoc(text string) map[string]any {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	var nodes []map[string]any
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if ticks, rest := fenceRun(line); ticks >= 3 && !strings.ContainsRune(rest, '`') {
			if closeIdx := findClosingFence(lines, i+1, ticks); closeIdx >= 0 {
				lang := "text"
				if fields := strings.Fields(rest); len(fields) > 0 {
					lang = fields[0]
				}
				body := strings.Join(lines[i+1:closeIdx], "\n")
				node := map[string]any{
					"type":  "codeBlock",
					"attrs": map[string]any{"language": lang},
				}
				if body != "" {
					node["content"] = []map[string]any{{"type": "text", "text": body}}
				}
				nodes = append(nodes, node)
				i = closeIdx
				continue
			}
			// Unclosed fence: fall back to plain unmarked paragraphs without linkification.
			for j := i; j < len(lines); j++ {
				nodes = append(nodes, plainParagraph(lines[j]))
			}
			break
		}
		p := map[string]any{"type": "paragraph"}
		if line != "" {
			p["content"] = adfRuns(line)
		}
		nodes = append(nodes, p)
	}
	return map[string]any{"type": "doc", "version": 1, "content": nodes}
}

func findClosingFence(lines []string, start, openTicks int) int {
	for i := start; i < len(lines); i++ {
		if ticks, rest := fenceRun(lines[i]); ticks >= openTicks && strings.TrimSpace(rest) == "" {
			return i
		}
	}
	return -1
}

func plainParagraph(line string) map[string]any {
	p := map[string]any{"type": "paragraph"}
	if line != "" {
		p["content"] = []map[string]any{{"type": "text", "text": line}}
	}
	return p
}

func fenceRun(line string) (ticks int, rest string) {
	spaces := 0
	for spaces < len(line) && spaces < 4 && line[spaces] == ' ' {
		spaces++
	}
	if spaces == 4 {
		return 0, ""
	}
	s := line[spaces:]
	for ticks < len(s) && s[ticks] == '`' {
		ticks++
	}
	if ticks < 3 {
		return 0, ""
	}
	return ticks, s[ticks:]
}

func adfRuns(line string) []map[string]any {
	matches := pullURLSpan.FindAllStringIndex(line, -1)
	if len(matches) == 0 {
		return []map[string]any{{"type": "text", "text": line}}
	}
	var runs []map[string]any
	appendPlain := func(s string) {
		if s == "" {
			return
		}
		if n := len(runs); n > 0 && runs[n-1]["marks"] == nil {
			runs[n-1]["text"] = runs[n-1]["text"].(string) + s
			return
		}
		runs = append(runs, map[string]any{"type": "text", "text": s})
	}
	pos := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		u := line[start:end]
		if !pullLinkBoundary(line, start, end) || checkPullURL(u) != nil {
			continue
		}
		appendPlain(line[pos:start])
		runs = append(runs, map[string]any{
			"type":  "text",
			"text":  u,
			"marks": []map[string]any{{"type": "link", "attrs": map[string]any{"href": u}}},
		})
		pos = end
	}
	appendPlain(line[pos:])
	return runs
}

func pullLinkBoundary(line string, start, end int) bool {
	leftOK := start == 0 || isLinkSpace(line[start-1]) ||
		(line[start-1] == '(' && (start == 1 || isLinkSpace(line[start-2])))
	if !leftOK {
		return false
	}
	i := end
	for i < len(line) && strings.ContainsRune(".,;:!?)", rune(line[i])) {
		i++
	}
	return i == len(line) || isLinkSpace(line[i])
}

func isLinkSpace(b byte) bool { return b == ' ' || b == '\t' }
