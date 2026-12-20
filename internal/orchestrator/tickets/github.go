package tickets

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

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

// Find lists open issues assigned to the owner with the trigger label. When the
// trigger label contains no commas it is passed as the REST labels filter;
// qualify still enforces case-insensitive matching.
func (g GitHub) Find(ctx context.Context) ([]Ticket, error) {
	var out []Ticket
	for page := 1; ; page++ {
		var issues []ghIssue
		q := url.Values{"state": {"open"}, "assignee": {g.Assignee}, "per_page": {strconv.Itoa(ghPageSize)}, "page": {strconv.Itoa(page)}}
		if label := strings.TrimSpace(g.Label); label != "" && !strings.Contains(label, ",") {
			q.Set("labels", label)
		}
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
			ID        int64     `json:"id"`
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
			var id string
			if c.ID != 0 {
				id = strconv.FormatInt(c.ID, 10)
			}
			mine := strings.EqualFold(c.User.Login, g.Assignee) && c.App == nil && c.UpdatedAt.Equal(c.CreatedAt)
			out = append(out, Remark{ID: id, ByOwner: mine, Body: c.Body, Created: c.CreatedAt})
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

// number reads the issue number from a key, which must name this repository.
func (g GitHub) number(key string) (int, error) {
	m := ghKey.FindStringSubmatch(key)
	if m == nil || !strings.EqualFold(m[1], g.Owner) || !strings.EqualFold(m[2], g.Repository) {
		return 0, fmt.Errorf("%q is not an issue in %s/%s", key, g.Owner, g.Repository)
	}
	return strconv.Atoi(m[3])
}
