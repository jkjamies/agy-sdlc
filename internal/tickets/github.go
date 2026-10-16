package tickets

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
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
}

func (g GitHub) Name() string { return "github:" + g.RepoConfig }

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

// number reads the issue number from a key, which must name this repository.
func (g GitHub) number(key string) (int, error) {
	m := ghKey.FindStringSubmatch(key)
	if m == nil || !strings.EqualFold(m[1], g.Owner) || !strings.EqualFold(m[2], g.Repository) {
		return 0, fmt.Errorf("%q is not an issue in %s/%s", key, g.Owner, g.Repository)
	}
	return strconv.Atoi(m[3])
}
