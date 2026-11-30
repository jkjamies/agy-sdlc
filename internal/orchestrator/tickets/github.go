package tickets

import (
	"context"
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

// API is the GitHub calls a GitHub source makes; githubapp.Client provides them.
type API interface {
	Do(ctx context.Context, method, path string, body, out any) error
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
}

func (g GitHub) Name() string { return "github:" + g.RepoConfig }

// TriggerLabel reports the trigger label configured on this GitHub source.
func (g GitHub) TriggerLabel() string { return strings.TrimSpace(g.Label) }

type ghIssue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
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
	n, err := g.number(key)
	if err != nil {
		return nil, err
	}
	var out []Remark
	for page := 1; page <= maxCommentPages; page++ {
		var comments []struct {
			Body      string    `json:"body"`
			CreatedAt time.Time `json:"created_at"`
			UpdatedAt time.Time `json:"updated_at"`
			User      struct {
				Login string `json:"login"`
			} `json:"user"`
			App *struct{} `json:"performed_via_github_app"`
		}
		q := url.Values{"since": {since.UTC().Format(time.RFC3339)}, "per_page": {strconv.Itoa(ghPageSize)}, "page": {strconv.Itoa(page)}}
		if err := g.API.Do(ctx, "GET", fmt.Sprintf("/repos/%s/%s/issues/%d/comments?%s", g.Owner, g.Repository, n, q.Encode()), nil, &comments); err != nil {
			return nil, fmt.Errorf("read comments on %s: %w", key, err)
		}
		for _, c := range comments {
			if c.CreatedAt.Before(since) {
				continue
			}
			mine := strings.EqualFold(c.User.Login, g.Assignee) && c.App == nil && c.UpdatedAt.Equal(c.CreatedAt)
			out = append(out, Remark{ByOwner: mine, Body: c.Body, Created: c.CreatedAt})
		}
		if len(comments) < ghPageSize {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%s has more than %d comments since %s", key, maxCommentPages*ghPageSize, since.UTC().Format(time.RFC3339))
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
		Source: "github", Key: fmt.Sprintf("%s/%s#%d", g.Owner, g.Repository, is.Number), URL: is.HTMLURL,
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

// GitHubHydrateData holds pre-pickup comments, embedded image URLs, and same-org linked items.
type GitHubHydrateData struct {
	Comments    []Remark
	ImageURLs   []string
	LinkedItems []GitHubLinkedItem
	Warnings    []string
}

var (
	mdImagePattern   = regexp.MustCompile(`!\[[^\]]*\]\((https://[^\s)]+)\)`)
	htmlImagePattern = regexp.MustCompile(`(?i)<img[^>]+src=["'](https://[^"'\s>]+)["']`)
	ghSameIssueURL   = regexp.MustCompile(`https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:issues|pull)/([0-9]+)`)
	ghCrossRef       = regexp.MustCompile(`(?:^|[\s(])([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)#([0-9]+)\b`)
	ghLocalRef       = regexp.MustCompile(`(?:^|[\s(])#([0-9]+)\b`)
)

var defaultGitHubImageHosts = []string{
	"github.com",
	"raw.githubusercontent.com",
	"user-images.githubusercontent.com",
	"private-user-images.githubusercontent.com",
	"objects.githubusercontent.com",
}

const maxGitHubLinkedItems = 10

// HydrateData reads pre-pickup comments, embedded GitHub image URLs, and same-org
// linked issues or pull requests for one GitHub issue.
func (g GitHub) HydrateData(ctx context.Context, key string) (GitHubHydrateData, error) {
	n, err := g.number(key)
	if err != nil {
		return GitHubHydrateData{}, err
	}
	var is ghIssue
	if err := g.API.Do(ctx, "GET", fmt.Sprintf("/repos/%s/%s/issues/%d", g.Owner, g.Repository, n), nil, &is); err != nil {
		return GitHubHydrateData{}, fmt.Errorf("hydrate %s: %w", key, err)
	}
	var out GitHubHydrateData
	texts := []string{is.Body}
	comments, err := g.Comments(ctx, key, time.Time{})
	if err != nil {
		out.Warnings = append(out.Warnings, "github comments: "+err.Error())
	} else {
		out.Comments = comments
		for _, c := range comments {
			texts = append(texts, c.Body)
		}
	}
	seenImg := map[string]bool{}
	for _, txt := range texts {
		for _, raw := range extractGitHubImages(txt) {
			if !seenImg[raw] && g.allowedImageURL(raw) {
				seenImg[raw] = true
				out.ImageURLs = append(out.ImageURLs, raw)
			}
		}
	}
	refs := g.extractSameOrgRefs(texts, n)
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
		out.LinkedItems = append(out.LinkedItems, GitHubLinkedItem{
			Repo:   ref.owner + "/" + ref.repo,
			Number: linked.Number,
			IsPR:   linked.PullRequest != nil,
			Title:  linked.Title,
			State:  linked.State,
			URL:    linked.HTMLURL,
			Body:   linked.Body,
		})
	}
	return out, nil
}

type ghRef struct {
	owner, repo string
	num         int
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
		for _, m := range ghSameIssueURL.FindAllStringSubmatch(txt, -1) {
			if n, err := strconv.Atoi(m[3]); err == nil {
				add(m[1], m[2], n)
			}
		}
		for _, m := range ghCrossRef.FindAllStringSubmatch(txt, -1) {
			if n, err := strconv.Atoi(m[3]); err == nil {
				add(m[1], m[2], n)
			}
		}
		for _, m := range ghLocalRef.FindAllStringSubmatch(txt, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				add(g.Owner, g.Repository, n)
			}
		}
	}
	return refs
}

func extractGitHubImages(text string) []string {
	var out []string
	for _, m := range mdImagePattern.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	for _, m := range htmlImagePattern.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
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
	if !g.allowedImageURL(rawURL) {
		return 0, fmt.Errorf("image URL %q is outside trusted GitHub hosts", rawURL)
	}
	if maxBytes <= 0 {
		maxBytes = 50 << 20
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return 0, err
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
		return 0, err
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

// number reads the issue number from a key, which must name this repository.
func (g GitHub) number(key string) (int, error) {
	m := ghKey.FindStringSubmatch(key)
	if m == nil || !strings.EqualFold(m[1], g.Owner) || !strings.EqualFold(m[2], g.Repository) {
		return 0, fmt.Errorf("%q is not an issue in %s/%s", key, g.Owner, g.Repository)
	}
	return strconv.Atoi(m[3])
}
