package tickets

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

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
				ID           string          `json:"id"`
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
		comments = append(comments, Remark{ID: strings.TrimSpace(c.ID), ByOwner: mine, Body: body, Created: created})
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

type jiraUser struct {
	AccountID string `json:"accountId"`
}

// jiraCommentPage is how many comments a page asks for.
const jiraCommentPage = 100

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
				ID           string          `json:"id"`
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
			out = append(out, Remark{ID: strings.TrimSpace(c.ID), ByOwner: mine, Body: body, Created: created})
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
