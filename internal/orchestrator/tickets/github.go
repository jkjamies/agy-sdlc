package tickets

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// API is the GitHub calls a GitHub source makes; githubapp.Client provides them.
type API interface {
	Do(ctx context.Context, method, path string, body, out any) error
}

type acceptAPI interface {
	DoAccept(ctx context.Context, method, path, accept string, body, out any) error
}

type downloadAPI interface {
	Download(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error)
}

func (g GitHub) doAccept(ctx context.Context, method, path, accept string, body, out any) error {
	if a, ok := g.API.(acceptAPI); ok && accept != "" {
		return a.DoAccept(ctx, method, path, accept, body, out)
	}
	return g.API.Do(ctx, method, path, body, out)
}

// GitHub finds qualifying issues in one repository. Its API must act for that
// repository with Issues read access, plus write access to comment.
type GitHub struct {
	API        API
	Owner      string // the GitHub owner of the repository
	Repository string // the repository's name
	RepoConfig string // the repo config the issues' work belongs to
	Assignee   string // the owner's login
	Label      string // the trigger label, such as "AGY"
	HTTP       *http.Client
	ImageHosts []string
	// LocalBlob optionally reads a file blob from a local gitx.Copies cache before
	// falling back to the GitHub contents API for blob/<sha> permalinks.
	LocalBlob func(ctx context.Context, owner, repo, sha, filePath string) ([]byte, bool)
}

func (g GitHub) Name() string { return "github:" + g.RepoConfig }

// TriggerLabel reports the trigger label configured on this GitHub source.
func (g GitHub) TriggerLabel() string { return strings.TrimSpace(g.Label) }

type ghIssue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	BodyHTML  string    `json:"body_html"`
	HTMLURL   string    `json:"html_url"`
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
	Labels    []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []struct {
		Login string `json:"login"`
	} `json:"assignees"`
	// Pull requests come back from the issues API too; this marks them.
	PullRequest *struct{} `json:"pull_request"`
}

const ghPageSize = 100

// Find lists open issues assigned to the owner with the trigger label. The
// label is matched here rather than in the query, so case doesn't matter.
func (g GitHub) Find(ctx context.Context) ([]Ticket, error) {
	var out []Ticket
	for page := 1; ; page++ {
		var issues []ghIssue
		q := url.Values{"state": {"open"}, "assignee": {g.Assignee}, "per_page": {strconv.Itoa(ghPageSize)}, "page": {strconv.Itoa(page)}}
		if err := g.API.Do(ctx, "GET", fmt.Sprintf("/repos/%s/%s/issues?%s", g.Owner, g.Repository, q.Encode()), nil, &issues); err != nil {
			return nil, fmt.Errorf("list issues in %s/%s: %w", g.Owner, g.Repository, err)
		}
		for _, is := range issues {
			if t, ok := g.qualify(is); ok {
				out = append(out, t)
			}
		}
		if len(issues) < ghPageSize {
			return out, nil
		}
	}
}

// Get reads one issue by its key.
func (g GitHub) Get(ctx context.Context, key string) (Ticket, bool, error) {
	n, err := g.number(key)
	if err != nil {
		return Ticket{}, false, err
	}
	var is ghIssue
	if err := g.API.Do(ctx, "GET", fmt.Sprintf("/repos/%s/%s/issues/%d", g.Owner, g.Repository, n), nil, &is); err != nil {
		return Ticket{}, false, fmt.Errorf("read %s: %w", key, err)
	}
	t, ok := g.qualify(is)
	return t, ok, nil
}

// Comment posts text on the issue.
func (g GitHub) Comment(ctx context.Context, key, text string) (time.Time, error) {
	n, err := g.number(key)
	if err != nil {
		return time.Time{}, err
	}
	var posted struct {
		CreatedAt time.Time `json:"created_at"`
	}
	err = g.API.Do(ctx, "POST", fmt.Sprintf("/repos/%s/%s/issues/%d/comments", g.Owner, g.Repository, n), map[string]any{"body": text}, &posted)
	return posted.CreatedAt, err
}

// Comments lists the issue's comments since a time. GitHub filters by the
// time a comment last changed; the result keeps only those made since.
//
// A comment is the owner's only when the owner's login wrote it, not
// through an app acting for them, and it was never edited: GitHub doesn't
// say who edited a comment, and anyone with write access can edit anyone's.
func (g GitHub) Comments(ctx context.Context, key string, since time.Time) ([]Remark, error) {
	remarks, _, err := g.readComments(ctx, key, since, "")
	return remarks, err
}

func (g GitHub) readComments(ctx context.Context, key string, since time.Time, accept string) ([]Remark, []string, error) {
	n, err := g.number(key)
	if err != nil {
		return nil, nil, err
	}
	var (
		out      []Remark
		bodyHTML []string
	)
	for page := 1; page <= maxCommentPages; page++ {
		var comments []struct {
			Body      string    `json:"body"`
			BodyHTML  string    `json:"body_html"`
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
			User      struct {
				Login string `json:"login"`
			} `json:"user"`
			App *struct{} `json:"performed_via_github_app"`
		}
		q := url.Values{"per_page": {strconv.Itoa(ghPageSize)}, "page": {strconv.Itoa(page)}}
		if !since.IsZero() {
			q.Set("since", since.UTC().Format(time.RFC3339))
		}
		if err := g.doAccept(ctx, "GET", fmt.Sprintf("/repos/%s/%s/issues/%d/comments?%s", g.Owner, g.Repository, n, q.Encode()), accept, nil, &comments); err != nil {
			return nil, nil, fmt.Errorf("read comments on %s: %w", key, err)
		}
		for _, c := range comments {
			if !since.IsZero() && c.CreatedAt.Before(since) {
				continue
			}
			mine := strings.EqualFold(c.User.Login, g.Assignee) && c.App == nil && c.UpdatedAt.Equal(c.CreatedAt)
			out = append(out, Remark{ByOwner: mine, Body: c.Body, Created: c.CreatedAt})
			if c.BodyHTML != "" {
				bodyHTML = append(bodyHTML, c.BodyHTML)
			}
		}
		if len(comments) < ghPageSize {
			return out, bodyHTML, nil
		}
	}
	if since.IsZero() {
		return nil, nil, fmt.Errorf("%s has more than %d comments", key, maxCommentPages*ghPageSize)
	}
	return nil, nil, fmt.Errorf("%s has more than %d comments since %s", key, maxCommentPages*ghPageSize, since.UTC().Format(time.RFC3339))
}

// Link comments with the pull request's URL alone, saying the agent opened
// it, since the comment is in the owner's name. GitHub shows the pull
// request's title beside the link by itself, and a title written here would
// be ticket text rendered as markdown in the owner's name. A pull request
// whose body says "Closes owner/repo#N" is linked by GitHub as well; the
// comment makes the link visible from the issue at once.
func (g GitHub) Link(ctx context.Context, key, _, link string) error {
	if err := checkPullURL(link); err != nil {
		return err
	}
	_, err := g.Comment(ctx, key, fmt.Sprintf("The agent opened %s.", link))
	return err
}

// Unlabel removes the trigger label from the issue, treating an
// already-unlabeled issue as a clean no-op while failing on issue-read errors
// (including 404).
func (g GitHub) Unlabel(ctx context.Context, key string) error {
	_, err := g.unlabel(ctx, key, g.Label)
	return err
}

// UnlabelRepo removes the repo:<repo> label from the issue, reporting whether
// a matching label was removed.
func (g GitHub) UnlabelRepo(ctx context.Context, key, repo string) (bool, error) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return false, nil
	}
	return g.unlabel(ctx, key, "repo:"+repo)
}

func (g GitHub) unlabel(ctx context.Context, key, target string) (bool, error) {
	n, err := g.number(key)
	if err != nil {
		return false, unlabelPreWriteError{err}
	}
	if strings.TrimSpace(target) == "" {
		return false, nil
	}
	var is ghIssue
	issuePath := fmt.Sprintf("/repos/%s/%s/issues/%d", g.Owner, g.Repository, n)
	if err := g.API.Do(ctx, http.MethodGet, issuePath, nil, &is); err != nil {
		return false, unlabelPreWriteError{fmt.Errorf("read %s: %w", key, err)}
	}
	names := make([]string, len(is.Labels))
	for i, l := range is.Labels {
		names[i] = l.Name
	}
	matches := matchingLabels(names, target)
	if len(matches) == 0 {
		return false, nil
	}
	removed := false
	for _, name := range matches {
		path := fmt.Sprintf("/repos/%s/%s/issues/%d/labels/%s", g.Owner, g.Repository, n, url.PathEscape(name))
		if err := g.API.Do(ctx, http.MethodDelete, path, nil, nil); err != nil {
			if isHTTPNotFound(err) {
				continue
			}
			wrapped := fmt.Errorf("remove label %s on %s: %w", name, key, err)
			if removed {
				return true, unlabelPartialError{wrapped}
			}
			if isPreWriteHTTPRejection(err) {
				return false, unlabelPreWriteError{wrapped}
			}
			return false, wrapped
		}
		removed = true
	}
	return removed, nil
}

func (g GitHub) qualify(is ghIssue) (Ticket, bool) {
	if is.PullRequest != nil || !strings.EqualFold(is.State, "open") {
		return Ticket{}, false
	}
	assigned := false
	for _, a := range is.Assignees {
		assigned = assigned || strings.EqualFold(a.Login, g.Assignee)
	}
	var labels []string
	for _, l := range is.Labels {
		labels = append(labels, l.Name)
	}
	if !assigned || !hasLabel(labels, g.Label) {
		return Ticket{}, false
	}
	return Ticket{
		Source: task.SourceGitHub, Key: fmt.Sprintf("%s/%s#%d", g.Owner, g.Repository, is.Number), URL: is.HTMLURL,
		Title: is.Title, Body: is.Body, Repo: g.RepoConfig, Labels: labels, Updated: is.UpdatedAt,
	}, true
}

var ghKey = regexp.MustCompile(`^([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)#([0-9]+)$`)

// GitHubLinkedItem is a same-org issue or pull request referenced by a GitHub issue.
type GitHubLinkedItem struct {
	Repo   string
	Number int
	IsPR   bool
	Title  string
	State  string
	URL    string
	Body   string
}

// GitHubRefItem summarizes one explicitly cited non-issue GitHub URL (pull
// request, commit, or blob/<sha> permalink).
type GitHubRefItem struct {
	ID    string
	Kind  string // "linked_issue", "commit", or "permalink"
	Title string
	URL   string
	Body  string
}

// GitHubRefData holds deterministically resolved non-issue GitHub URL items.
type GitHubRefData struct {
	Items        []GitHubRefItem
	ResolvedURLs []string
	Warnings     []string
}

// GitHubHydrateData holds pre-pickup comments, embedded image/file attachment URLs,
// same-org linked items, and resolved commit/blob permalink items.
type GitHubHydrateData struct {
	Comments        []Remark
	ImageURLs       []string
	KnownImageURLs  []string
	FileURLs        []string
	LinkedItems     []GitHubLinkedItem
	RefItems        []GitHubRefItem
	ResolvedRefURLs []string
	Warnings        []string
}

var (
	mdImagePattern     = regexp.MustCompile(`!\[[^\]]*\]\((https://[^\s)]+)\)`)
	htmlImagePattern   = regexp.MustCompile(`(?i)<img\b[^>]*?\ssrc=["'](https://[^"'\s>]+)["']`)
	htmlHrefPattern    = regexp.MustCompile(`(?i)<a\b[^>]*?\shref=["'](https://[^"'\s>]+)["']`)
	ghFileAttachURL    = regexp.MustCompile(`https://github\.com/user-attachments/files/[A-Za-z0-9_./%+-]+`)
	githubAssetUUID    = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	ghSameIssueURL     = regexp.MustCompile(`https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:issues|pull)/([0-9]+)`)
	ghCrossRef         = regexp.MustCompile(`(?:^|[\s(])([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)#([0-9]+)\b`)
	ghLocalRef         = regexp.MustCompile(`(?:^|[\s(])#([0-9]+)\b`)
	ghPullURLPattern   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/([0-9]+)(?:/(?:files|commits))?(?:[?#].*)?$`)
	ghCommitURLPattern = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/commit/([0-9a-fA-F]{7,40})(?:[?#].*)?$`)
	ghBlobURLPattern   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/blob/([0-9a-fA-F]{7,40})/([^\s?#]+)(?:#L([0-9]+)(?:-L?([0-9]+))?)?$`)
)

// StripURLQuery removes any query string and fragment from a URL so short-lived
// signed parameters such as ?jwt=... are never stored, cached, or logged.
func StripURLQuery(raw string) string {
	return ctxbundle.StripURLQuery(raw)
}

var defaultGitHubImageHosts = []string{
	"github.com",
	"raw.githubusercontent.com",
	"user-images.githubusercontent.com",
	"private-user-images.githubusercontent.com",
	"objects.githubusercontent.com",
}

const (
	maxGitHubLinkedItems = 10
	maxGitHubLinkedPRs   = 5
	maxGitHubCommits     = 5
	maxGitHubBlobs       = 8
	maxGitHubPRFiles     = 30
	maxGitHubPRDiffBytes = 32 << 10
	maxGitHubCommitBytes = 16 << 10
	maxGitHubBlobBytes   = 16 << 10
	maxGitHubRawBlob     = 64 << 10
	maxGitHubBlobLines   = 200
	blobAnchorContext    = 10
)

// HydrateData reads pre-pickup comments, embedded GitHub image URLs, and same-org
// linked issues or pull requests for one GitHub issue.
func (g GitHub) HydrateData(ctx context.Context, key string) (GitHubHydrateData, error) {
	n, err := g.number(key)
	if err != nil {
		return GitHubHydrateData{}, err
	}
	var is ghIssue
	if err := g.doAccept(ctx, "GET", fmt.Sprintf("/repos/%s/%s/issues/%d", g.Owner, g.Repository, n), "application/vnd.github.full+json", nil, &is); err != nil {
		return GitHubHydrateData{}, fmt.Errorf("hydrate %s: %w", key, err)
	}
	var out GitHubHydrateData
	texts := []string{is.Body}
	var htmlTexts []string
	if is.BodyHTML != "" {
		htmlTexts = append(htmlTexts, is.BodyHTML)
	}
	comments, commentHTMLs, err := g.readComments(ctx, key, time.Time{}, "application/vnd.github.full+json")
	if err != nil {
		out.Warnings = append(out.Warnings, "github comments: "+err.Error())
	} else {
		out.Comments = comments
		for _, c := range comments {
			texts = append(texts, c.Body)
		}
		htmlTexts = append(htmlTexts, commentHTMLs...)
	}
	seenClean := map[string]bool{}
	resolvedUUIDs := map[string]bool{}
	for _, htxt := range htmlTexts {
		for _, raw := range extractGitHubHTMLImages(htxt) {
			if !g.allowedImageURL(raw) {
				continue
			}
			clean := StripURLQuery(raw)
			if !seenClean[clean] {
				seenClean[clean] = true
				out.ImageURLs = append(out.ImageURLs, raw)
				if uuid := githubAssetUUID.FindString(clean); uuid != "" {
					resolvedUUIDs[strings.ToLower(uuid)] = true
				}
			}
		}
	}
	seenKnown := map[string]bool{}
	for _, txt := range texts {
		for _, raw := range extractGitHubImages(txt) {
			if !g.allowedImageURL(raw) {
				continue
			}
			clean := StripURLQuery(raw)
			uuid := strings.ToLower(githubAssetUUID.FindString(clean))
			if seenClean[clean] || (uuid != "" && resolvedUUIDs[uuid]) {
				if !seenKnown[raw] {
					seenKnown[raw] = true
					out.KnownImageURLs = append(out.KnownImageURLs, raw)
				}
				continue
			}
			seenClean[clean] = true
			out.ImageURLs = append(out.ImageURLs, raw)
		}
	}
	seenFile := map[string]bool{}
	addFileURL := func(raw string) {
		raw = strings.TrimSpace(raw)
		if !g.allowedFileURL(raw) {
			return
		}
		clean := StripURLQuery(raw)
		if clean == "" || seenFile[clean] {
			return
		}
		seenFile[clean] = true
		out.FileURLs = append(out.FileURLs, raw)
	}
	for _, htxt := range htmlTexts {
		for _, href := range extractGitHubHTMLHrefs(htxt) {
			addFileURL(href)
		}
	}
	for _, txt := range texts {
		for _, raw := range extractGitHubFileURLs(txt) {
			addFileURL(raw)
		}
	}
	refs := g.extractSameOrgRefs(texts, n)
	prFilesFetched := 0
	for _, ref := range refs {
		if len(out.LinkedItems) >= maxGitHubLinkedItems {
			break
		}
		var linked ghIssue
		apiPath := fmt.Sprintf("/repos/%s/%s/issues/%d", ref.owner, ref.repo, ref.num)
		if err := g.API.Do(ctx, "GET", apiPath, nil, &linked); err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("github linked %s/%s#%d: %v", ref.owner, ref.repo, ref.num, err))
			continue
		}
		body := linked.Body
		if linked.PullRequest != nil && prFilesFetched < maxGitHubLinkedPRs {
			prFilesFetched++
			if filesText, ferr := fetchPRFilesSummary(ctx, g.API, ref.owner, ref.repo, ref.num); ferr != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github PR files %s/%s#%d: %v", ref.owner, ref.repo, ref.num, ferr))
			} else if filesText != "" {
				body = joinSections(body, filesText)
			}
		}
		out.LinkedItems = append(out.LinkedItems, GitHubLinkedItem{
			Repo:   ref.owner + "/" + ref.repo,
			Number: linked.Number,
			IsPR:   linked.PullRequest != nil,
			Title:  linked.Title,
			State:  linked.State,
			URL:    linked.HTMLURL,
			Body:   body,
		})
	}
	if g.API != nil {
		var refURLs []string
		for _, txt := range texts {
			for _, u := range ctxbundle.ExtractURLs(txt) {
				if ghCommitURLPattern.MatchString(u) || ghBlobURLPattern.MatchString(u) {
					refURLs = append(refURLs, u)
				}
			}
		}
		if len(refURLs) > 0 {
			resolved, _ := (GitHubRefResolver{API: g.API, LocalBlob: g.LocalBlob}).ResolveURLs(ctx, refURLs)
			out.RefItems = resolved.Items
			out.ResolvedRefURLs = resolved.ResolvedURLs
			out.Warnings = append(out.Warnings, resolved.Warnings...)
		}
	}
	return out, nil
}

type ghRef struct {
	owner, repo string
	num         int
}

var ordinalRefNouns = map[string]bool{
	"verify":   true,
	"review":   true,
	"round":    true,
	"pass":     true,
	"step":     true,
	"phase":    true,
	"attempt":  true,
	"run":      true,
	"option":   true,
	"item":     true,
	"case":     true,
	"comment":  true,
	"check":    true,
	"turn":     true,
	"trial":    true,
	"stage":    true,
	"layer":    true,
	"part":     true,
	"version":  true,
	"example":  true,
	"test":     true,
	"scenario": true,
	"thread":   true,
	"batch":    true,
	"worker":   true,
	"slot":     true,
}

func (g GitHub) extractSameOrgRefs(texts []string, selfNum int) []ghRef {
	seen := map[string]bool{
		strings.ToLower(fmt.Sprintf("%s/%s#%d", g.Owner, g.Repository, selfNum)): true,
	}
	var refs []ghRef
	add := func(owner, repo string, num int) {
		if num <= 0 || !strings.EqualFold(owner, g.Owner) {
			return
		}
		k := strings.ToLower(fmt.Sprintf("%s/%s#%d", owner, repo, num))
		if seen[k] {
			return
		}
		seen[k] = true
		refs = append(refs, ghRef{owner: owner, repo: repo, num: num})
	}
	for _, txt := range texts {
		for _, u := range ctxbundle.ExtractURLs(txt) {
			if m := ghSameIssueURL.FindStringSubmatch(u); m != nil {
				if n, err := strconv.Atoi(m[3]); err == nil {
					add(m[1], m[2], n)
				}
			}
		}
		cleaned := ctxbundle.StripMarkdownCode(txt)
		for _, m := range ghCrossRef.FindAllStringSubmatch(cleaned, -1) {
			if n, err := strconv.Atoi(m[3]); err == nil {
				add(m[1], m[2], n)
			}
		}
		for _, m := range ghLocalRef.FindAllStringSubmatchIndex(cleaned, -1) {
			if isOrdinalLocalRef(cleaned, m[2]-1) {
				continue
			}
			if n, err := strconv.Atoi(cleaned[m[2]:m[3]]); err == nil {
				add(g.Owner, g.Repository, n)
			}
		}
	}
	return refs
}

func isOrdinalLocalRef(text string, hashIdx int) bool {
	if hashIdx <= 0 || text[hashIdx-1] == '(' || text[hashIdx-1] == '\n' || text[hashIdx-1] == '\r' {
		return false
	}
	i := hashIdx
	sawSpace := false
	for i > 0 && (text[i-1] == ' ' || text[i-1] == '\t') {
		sawSpace = true
		i--
	}
	if !sawSpace {
		return false
	}
	for i > 0 && (text[i-1] == '*' || text[i-1] == '_') {
		i--
	}
	end := i
	for i > 0 && isASCIIWordByte(text[i-1]) {
		i--
	}
	if i == end || (i > 0 && text[i-1] == '-') || (i >= 2 && text[i-1] == '_' && isASCIIWordByte(text[i-2])) {
		return false
	}
	return ordinalRefNouns[strings.ToLower(text[i:end])]
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func extractGitHubImages(text string) []string {
	var out []string
	for _, m := range mdImagePattern.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return append(out, extractGitHubHTMLImages(text)...)
}

func extractGitHubHTMLImages(text string) []string {
	var out []string
	for _, m := range htmlImagePattern.FindAllStringSubmatch(text, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func extractGitHubHTMLHrefs(text string) []string {
	var out []string
	for _, m := range htmlHrefPattern.FindAllStringSubmatch(text, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func extractGitHubFileURLs(text string) []string {
	var out []string
	for _, u := range ctxbundle.ExtractURLs(text) {
		if ghFileAttachURL.MatchString(u) {
			out = append(out, u)
		}
	}
	return out
}

func (g GitHub) allowedFileURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if !strings.HasPrefix(u.Path, "/user-attachments/files/") {
		return false
	}
	if len(g.ImageHosts) > 0 {
		for _, h := range g.ImageHosts {
			if strings.EqualFold(u.Host, h) {
				return true
			}
		}
		return false
	}
	return strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Host, "github.com")
}

func (g GitHub) allowedImageURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	if len(g.ImageHosts) > 0 {
		for _, h := range g.ImageHosts {
			if strings.EqualFold(u.Host, h) {
				return true
			}
		}
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	for _, h := range defaultGitHubImageHosts {
		if strings.EqualFold(u.Host, h) {
			return true
		}
	}
	return false
}

// DownloadImage downloads an embedded GitHub image into dst up to maxBytes,
// stripping Authorization headers across host redirects and refusing non-HTTPS redirects.
func (g GitHub) DownloadImage(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	cleanURL := StripURLQuery(rawURL)
	if !g.allowedImageURL(rawURL) {
		return 0, fmt.Errorf("image URL %q is outside trusted GitHub hosts", cleanURL)
	}
	if maxBytes <= 0 {
		maxBytes = 50 << 20
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return 0, fmt.Errorf("download GitHub image %s: invalid URL", cleanURL)
	}
	hc := g.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 2 * time.Minute}
	}
	client := *hc
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("GitHub image redirected %d times", len(via))
		}
		origin := via[0].URL
		if next.URL.Scheme != origin.Scheme || next.URL.Host != origin.Host {
			next.Header.Del("Authorization")
			if !strings.EqualFold(next.URL.Scheme, "https") && !slices.ContainsFunc(g.ImageHosts, func(h string) bool { return strings.EqualFold(h, next.URL.Host) }) {
				return fmt.Errorf("GitHub image redirected to non-https scheme %s", next.URL.Scheme)
			}
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return 0, fmt.Errorf("download GitHub image %s: %s failed", cleanURL, ue.Op)
		}
		return 0, fmt.Errorf("download GitHub image %s: request failed", cleanURL)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("download GitHub image: %s", resp.Status)
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return n, err
	}
	if n > maxBytes {
		return n, fmt.Errorf("GitHub image exceeds %d bytes", maxBytes)
	}
	return n, nil
}

// DownloadFile downloads a non-image GitHub issue file attachment
// (github.com/user-attachments/files/...) into dst up to maxBytes, sending
// Authorization only to the initial host and stripping Authorization across
// cross-origin HTTPS redirects.
func (g GitHub) DownloadFile(ctx context.Context, rawURL string, dst io.Writer, maxBytes int64) (int64, error) {
	cleanURL := StripURLQuery(rawURL)
	if !g.allowedFileURL(rawURL) {
		return 0, fmt.Errorf("file URL %q is outside trusted GitHub attachment paths", cleanURL)
	}
	if d, ok := g.API.(downloadAPI); ok {
		return d.Download(ctx, rawURL, dst, maxBytes)
	}
	return g.DownloadImage(ctx, rawURL, dst, maxBytes)
}

// GitHubRefResolver deterministically resolves explicitly cited non-issue
// GitHub URLs (pull requests, commits, and blob/<sha> permalinks) in O(1)
// lookups per URL across any repository readable by API.
type GitHubRefResolver struct {
	API       API
	LocalBlob func(ctx context.Context, owner, repo, sha, filePath string) ([]byte, bool)
}

// ResolveURLs resolves explicitly cited non-issue GitHub URLs (pull requests,
// commits, and blob/<sha> permalinks) within strict per-kind count and size bounds.
func (r GitHubRefResolver) ResolveURLs(ctx context.Context, urls []string) (GitHubRefData, error) {
	var out GitHubRefData
	if r.API == nil && r.LocalBlob == nil {
		return out, nil
	}
	seenPR := map[string]bool{}
	seenCommit := map[string]bool{}
	seenBlob := map[string]bool{}
	prCount, commitCount, blobCount := 0, 0, 0
	for _, raw := range urls {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		trimmed := strings.TrimSpace(raw)
		if m := ghPullURLPattern.FindStringSubmatch(trimmed); m != nil {
			owner, repo := m[1], m[2]
			num, err := strconv.Atoi(m[3])
			if err != nil || num <= 0 || !validGHSegment(owner) || !validGHSegment(repo) {
				continue
			}
			key := strings.ToLower(fmt.Sprintf("%s/%s#%d", owner, repo, num))
			if seenPR[key] {
				out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
				continue
			}
			if prCount >= maxGitHubLinkedPRs || r.API == nil {
				continue
			}
			seenPR[key] = true
			prCount++
			item, err := fetchGitHubPR(ctx, r.API, owner, repo, num)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github PR %s/%s#%d: %v", owner, repo, num, err))
				continue
			}
			out.Items = append(out.Items, item)
			out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
			if item.URL != "" && item.URL != trimmed {
				out.ResolvedURLs = append(out.ResolvedURLs, item.URL)
			}
			continue
		}
		if m := ghCommitURLPattern.FindStringSubmatch(trimmed); m != nil {
			owner, repo, sha := m[1], m[2], strings.ToLower(m[3])
			if !validGHSegment(owner) || !validGHSegment(repo) {
				continue
			}
			key := strings.ToLower(owner + "/" + repo + "@" + sha)
			if seenCommit[key] {
				out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
				continue
			}
			if commitCount >= maxGitHubCommits || r.API == nil {
				continue
			}
			seenCommit[key] = true
			commitCount++
			item, err := fetchGitHubCommit(ctx, r.API, owner, repo, sha, trimmed)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github commit %s/%s@%s: %v", owner, repo, shortCommit(sha), err))
				continue
			}
			out.Items = append(out.Items, item)
			out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
			continue
		}
		if m := ghBlobURLPattern.FindStringSubmatch(trimmed); m != nil {
			owner, repo, sha, rawPath := m[1], m[2], strings.ToLower(m[3]), m[4]
			decodedPath, derr := url.PathUnescape(rawPath)
			if derr != nil || !validGHSegment(owner) || !validGHSegment(repo) || !validBlobPath(decodedPath) {
				continue
			}
			startLine, _ := strconv.Atoi(m[5])
			endLine, _ := strconv.Atoi(m[6])
			if endLine < startLine {
				endLine = startLine
			}
			key := strings.ToLower(fmt.Sprintf("%s/%s@%s:%s#%d-%d", owner, repo, sha, decodedPath, startLine, endLine))
			if seenBlob[key] {
				out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
				continue
			}
			if blobCount >= maxGitHubBlobs {
				continue
			}
			seenBlob[key] = true
			blobCount++
			item, err := r.fetchGitHubBlob(ctx, owner, repo, sha, decodedPath, startLine, endLine, trimmed)
			if err != nil {
				out.Warnings = append(out.Warnings, fmt.Sprintf("github blob %s/%s@%s/%s: %v", owner, repo, shortCommit(sha), decodedPath, err))
				continue
			}
			out.Items = append(out.Items, item)
			out.ResolvedURLs = append(out.ResolvedURLs, trimmed)
		}
	}
	return out, nil
}

func validGHSegment(s string) bool {
	return s != "" && s != "." && s != ".."
}

func validBlobPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\\') || strings.IndexByte(p, 0) >= 0 {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func shortCommit(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

func joinSections(a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "\n\n" + b
	}
}

func fetchGitHubPR(ctx context.Context, api API, owner, repo string, num int) (GitHubRefItem, error) {
	var pr struct {
		Number       int    `json:"number"`
		Title        string `json:"title"`
		State        string `json:"state"`
		Merged       bool   `json:"merged"`
		HTMLURL      string `json:"html_url"`
		Body         string `json:"body"`
		Additions    int    `json:"additions"`
		Deletions    int    `json:"deletions"`
		ChangedFiles int    `json:"changed_files"`
	}
	if err := api.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, num), nil, &pr); err != nil {
		return GitHubRefItem{}, err
	}
	state := pr.State
	if pr.Merged {
		state = "merged"
	}
	filesText, _ := fetchPRFilesSummary(ctx, api, owner, repo, num)
	var head strings.Builder
	if pr.ChangedFiles > 0 || pr.Additions > 0 || pr.Deletions > 0 {
		fmt.Fprintf(&head, "Stats: %d files changed (+%d/-%d)", pr.ChangedFiles, pr.Additions, pr.Deletions)
	}
	body := joinSections(joinSections(head.String(), pr.Body), filesText)
	prURL := pr.HTMLURL
	if prURL == "" {
		prURL = fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, repo, num)
	}
	return GitHubRefItem{
		ID:    fmt.Sprintf("gh-pr-%s-%s-%d", strings.ToLower(owner), strings.ToLower(repo), num),
		Kind:  "linked_issue",
		Title: fmt.Sprintf("%s/%s#%d (PR, %s): %s", owner, repo, num, state, pr.Title),
		URL:   prURL,
		Body:  body,
	}, nil
}

func fetchPRFilesSummary(ctx context.Context, api API, owner, repo string, num int) (string, error) {
	var files []struct {
		Filename  string `json:"filename"`
		Status    string `json:"status"`
		Additions int    `json:"additions"`
		Deletions int    `json:"deletions"`
		Patch     string `json:"patch"`
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/files?per_page=%d", owner, repo, num, maxGitHubPRFiles)
	if err := api.Do(ctx, http.MethodGet, path, nil, &files); err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", nil
	}
	var sb strings.Builder
	sb.WriteString("## Changed files\n")
	for _, f := range files {
		fmt.Fprintf(&sb, "- %s (%s, +%d/-%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
	}
	for _, f := range files {
		if strings.TrimSpace(f.Patch) == "" {
			continue
		}
		block := fmt.Sprintf("\n### %s\n```diff\n%s\n```\n", f.Filename, strings.TrimRight(f.Patch, "\n"))
		if sb.Len()+len(block) > maxGitHubPRDiffBytes {
			sb.WriteString("\n... [remaining PR patches omitted at size cap]\n")
			break
		}
		sb.WriteString(block)
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

func fetchGitHubCommit(ctx context.Context, api API, owner, repo, sha, rawURL string) (GitHubRefItem, error) {
	var c struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
				Date string `json:"date"`
			} `json:"author"`
		} `json:"commit"`
		Stats struct {
			Additions int `json:"additions"`
			Deletions int `json:"deletions"`
		} `json:"stats"`
		Files []struct {
			Filename  string `json:"filename"`
			Status    string `json:"status"`
			Additions int    `json:"additions"`
			Deletions int    `json:"deletions"`
			Patch     string `json:"patch"`
		} `json:"files"`
	}
	if err := api.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/commits/%s", owner, repo, sha), nil, &c); err != nil {
		return GitHubRefItem{}, err
	}
	fullSHA := c.SHA
	if fullSHA == "" {
		fullSHA = sha
	}
	subject, _, _ := strings.Cut(strings.TrimSpace(c.Commit.Message), "\n")
	var sb strings.Builder
	fmt.Fprintf(&sb, "Commit: %s\n", fullSHA)
	if c.Commit.Author.Date != "" {
		fmt.Fprintf(&sb, "Date: %s\n", c.Commit.Author.Date)
	}
	fmt.Fprintf(&sb, "Stats: %d files (+%d/-%d)\n\n%s\n", len(c.Files), c.Stats.Additions, c.Stats.Deletions, strings.TrimSpace(c.Commit.Message))
	if len(c.Files) > 0 {
		sb.WriteString("\n## Changed files\n")
		for i, f := range c.Files {
			if i >= maxGitHubPRFiles {
				fmt.Fprintf(&sb, "... (+%d more files)\n", len(c.Files)-i)
				break
			}
			fmt.Fprintf(&sb, "- %s (%s, +%d/-%d)\n", f.Filename, f.Status, f.Additions, f.Deletions)
		}
		for _, f := range c.Files {
			if strings.TrimSpace(f.Patch) == "" {
				continue
			}
			block := fmt.Sprintf("\n### %s\n```diff\n%s\n```\n", f.Filename, strings.TrimRight(f.Patch, "\n"))
			if sb.Len()+len(block) > maxGitHubCommitBytes {
				sb.WriteString("\n... [remaining commit patches omitted at size cap]\n")
				break
			}
			sb.WriteString(block)
		}
	}
	cURL := c.HTMLURL
	if cURL == "" {
		cURL = rawURL
	}
	return GitHubRefItem{
		ID:    fmt.Sprintf("gh-commit-%s-%s-%s", strings.ToLower(owner), strings.ToLower(repo), shortCommit(fullSHA)),
		Kind:  "commit",
		Title: fmt.Sprintf("%s/%s@%s: %s", owner, repo, shortCommit(fullSHA), subject),
		URL:   cURL,
		Body:  strings.TrimRight(sb.String(), "\n"),
	}, nil
}

func (r GitHubRefResolver) fetchGitHubBlob(ctx context.Context, owner, repo, sha, filePath string, startLine, endLine int, rawURL string) (GitHubRefItem, error) {
	var rawBytes []byte
	if r.LocalBlob != nil {
		if local, ok := r.LocalBlob(ctx, owner, repo, sha, filePath); ok {
			rawBytes = local
		}
	}
	if rawBytes == nil {
		if r.API == nil {
			return GitHubRefItem{}, errors.New("no GitHub API client available")
		}
		var content struct {
			Type     string `json:"type"`
			Encoding string `json:"encoding"`
			Content  string `json:"content"`
			Size     int    `json:"size"`
		}
		segs := strings.Split(filePath, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		apiPath := fmt.Sprintf("/repos/%s/%s/contents/%s?ref=%s", owner, repo, strings.Join(segs, "/"), url.QueryEscape(sha))
		if err := r.API.Do(ctx, http.MethodGet, apiPath, nil, &content); err != nil {
			return GitHubRefItem{}, err
		}
		if content.Type != "file" || !strings.EqualFold(content.Encoding, "base64") {
			return GitHubRefItem{}, fmt.Errorf("unsupported blob type %q (%s)", content.Type, content.Encoding)
		}
		if content.Size > maxGitHubRawBlob {
			return GitHubRefItem{}, fmt.Errorf("blob exceeds %d-byte limit", maxGitHubRawBlob)
		}
		cleaned := strings.ReplaceAll(content.Content, "\n", "")
		decoded, err := base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			return GitHubRefItem{}, err
		}
		rawBytes = decoded
	}
	if len(rawBytes) > maxGitHubRawBlob {
		rawBytes = rawBytes[:maxGitHubRawBlob]
	}
	snippet := formatBlobWindow(string(rawBytes), startLine, endLine)
	title := fmt.Sprintf("%s/%s %s@%s", owner, repo, filePath, shortCommit(sha))
	if startLine > 0 {
		if endLine > startLine {
			title = fmt.Sprintf("%s#L%d-L%d", title, startLine, endLine)
		} else {
			title = fmt.Sprintf("%s#L%d", title, startLine)
		}
	}
	idBase := fmt.Sprintf("gh-blob-%s-%s-%s-%s", strings.ToLower(owner), strings.ToLower(repo), shortCommit(sha), strings.ReplaceAll(filePath, "/", "-"))
	if startLine > 0 {
		idBase = fmt.Sprintf("%s-l%d", idBase, startLine)
	}
	return GitHubRefItem{
		ID:    idBase,
		Kind:  "permalink",
		Title: title,
		URL:   rawURL,
		Body:  snippet,
	}, nil
}

func formatBlobWindow(text string, startLine, endLine int) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(text, "\n")
	from := 1
	to := len(lines)
	if startLine > 0 {
		from = max(1, startLine-blobAnchorContext)
		if endLine < startLine {
			endLine = startLine
		}
		to = min(len(lines), endLine+blobAnchorContext)
	}
	if to-from+1 > maxGitHubBlobLines {
		to = from + maxGitHubBlobLines - 1
	}
	var sb strings.Builder
	for ln := from; ln <= to && ln <= len(lines); ln++ {
		entry := fmt.Sprintf("%d: %s\n", ln, lines[ln-1])
		if sb.Len()+len(entry) > maxGitHubBlobBytes {
			sb.WriteString("... [blob truncated at size cap]\n")
			break
		}
		sb.WriteString(entry)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// number reads the issue number from a key, which must name this repository.
func (g GitHub) number(key string) (int, error) {
	m := ghKey.FindStringSubmatch(key)
	if m == nil || !strings.EqualFold(m[1], g.Owner) || !strings.EqualFold(m[2], g.Repository) {
		return 0, fmt.Errorf("%q is not an issue in %s/%s", key, g.Owner, g.Repository)
	}
	return strconv.Atoi(m[3])
}
