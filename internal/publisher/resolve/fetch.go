package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// GraphQL is the one call Fetch needs.
type GraphQL interface {
	GraphQL(ctx context.Context, query string, vars map[string]any, out any) error
}

// maxThreads, maxComments, and maxCommentPages bound how many review threads
// and pull request comments Fetch reads before falling back to watermark-bounded
// tail inspection or handing off to a person.
const (
	maxThreads      = 100
	maxComments     = 100
	maxCommentPages = 20
)

const query = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      id isDraft number url title body state headRefName headRefOid baseRefName baseRef{target{oid}} reviewDecision isCrossRepository mergeable mergeStateStatus
      author{login __typename}
      labels(first:50){nodes{name}}
      timelineItems(last:50,itemTypes:[LABELED_EVENT]){nodes{... on LabeledEvent{createdAt label{name}}}}
      readied: timelineItems(first:1,itemTypes:[READY_FOR_REVIEW_EVENT,CONVERT_TO_DRAFT_EVENT]){nodes{__typename}}
      reviews(last:100){nodes{author{login __typename} state submittedAt commit{oid} body comments(first:20){totalCount nodes{body}}}}
      commits(last:100){nodes{commit{oid message authoredDate committedDate}}}
      comments(first:100){totalCount pageInfo{hasNextPage endCursor} nodes{fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt reactions(first:20){nodes{content createdAt user{login}}}}}
      reviewThreads(first:100){totalCount nodes{
        id isResolved path line originalLine
        first: comments(first:1){nodes{...c reactions(first:20){nodes{content createdAt user{login}}}}}
        recent: comments(last:30){nodes{...c}}
      }}
    }
  }
}
fragment c on PullRequestReviewComment { fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt }`

const commentsPageQuery = `query($owner:String!,$repo:String!,$number:Int!,$cursor:String!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      comments(first:100,after:$cursor){totalCount pageInfo{hasNextPage endCursor} nodes{fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt reactions(first:20){nodes{content createdAt user{login}}}}}
    }
  }
}`

const commentsTailQuery = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      comments(last:100){totalCount nodes{fullDatabaseId author{login __typename} body createdAt updatedAt lastEditedAt reactions(first:20){nodes{content createdAt user{login}}}}}
    }
  }
}`

type gqlPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type gqlComments struct {
	TotalCount int          `json:"totalCount"`
	PageInfo   gqlPageInfo  `json:"pageInfo"`
	Nodes      []gqlComment `json:"nodes"`
}

type gqlAuthor struct {
	Login string `json:"login"`
	Type  string `json:"__typename"`
}

type gqlComment struct {
	FullDatabaseID json.RawMessage `json:"fullDatabaseId"`
	DatabaseID     int64           `json:"databaseId"`
	Author         gqlAuthor       `json:"author"`
	Body           string          `json:"body"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
	LastEditedAt   *time.Time      `json:"lastEditedAt"`
	Reactions      struct {
		Nodes []struct {
			Content   string    `json:"content"`
			CreatedAt time.Time `json:"createdAt"`
			User      struct {
				Login string `json:"login"`
			} `json:"user"`
		} `json:"nodes"`
	} `json:"reactions"`
}

func (c gqlComment) id() int64 {
	if len(c.FullDatabaseID) > 0 {
		s := strings.Trim(strings.TrimSpace(string(c.FullDatabaseID)), "\"")
		if s != "" && s != "null" {
			if v, err := strconv.ParseInt(s, 10, 64); err == nil {
				return v
			}
		}
	}
	return c.DatabaseID
}

func (c gqlComment) comment() Comment {
	authorType := c.Author.Type
	if authorType == "" {
		authorType = "Unknown"
	}
	out := Comment{
		DatabaseID: c.id(),
		Author:     c.Author.Login,
		AuthorType: authorType,
		Body:       c.Body,
		CreatedAt:  c.CreatedAt,
		UpdatedAt:  c.UpdatedAt,
		Edited:     c.LastEditedAt != nil,
	}
	for _, r := range c.Reactions.Nodes {
		out.Reactions = append(out.Reactions, Reaction{Content: r.Content, User: r.User.Login, CreatedAt: r.CreatedAt})
	}
	return out
}

type gqlReview struct {
	Author      gqlAuthor `json:"author"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
	Commit      *struct {
		OID string `json:"oid"`
	} `json:"commit"`
	Body     string `json:"body"`
	Comments struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Body string `json:"body"`
		} `json:"nodes"`
	} `json:"comments"`
}

func (r gqlReview) review() Review {
	rv := Review{
		Author:      r.Author.Login,
		AuthorType:  r.Author.Type,
		State:       r.State,
		SubmittedAt: r.SubmittedAt,
		Body:        r.Body,
		AllComments: r.Comments.TotalCount <= len(r.Comments.Nodes),
	}
	if r.Commit != nil {
		rv.Commit = r.Commit.OID
	}
	for _, c := range r.Comments.Nodes {
		rv.CommentBodies = append(rv.CommentBodies, c.Body)
	}
	return rv
}

type gqlReviewThread struct {
	ID           string      `json:"id"`
	IsResolved   bool        `json:"isResolved"`
	Path         string      `json:"path"`
	Line         *int        `json:"line"`
	OriginalLine *int        `json:"originalLine"`
	First        gqlComments `json:"first"`
	Recent       gqlComments `json:"recent"`
}

func (t gqlReviewThread) thread() Thread {
	th := Thread{ID: t.ID, IsResolved: t.IsResolved, Path: t.Path}
	switch {
	case t.Line != nil:
		th.Line = *t.Line
	case t.OriginalLine != nil:
		th.Line = *t.OriginalLine
	}
	seen := map[int64]bool{}
	for _, list := range []gqlComments{t.First, t.Recent} {
		for _, c := range list.Nodes {
			id := c.id()
			if !seen[id] {
				seen[id] = true
				th.Comments = append(th.Comments, c.comment())
			}
		}
	}
	return th
}

type gqlPullRequest struct {
	ID          string `json:"id"`
	IsDraft     bool   `json:"isDraft"`
	Number      int    `json:"number"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	State       string `json:"state"`
	HeadRefName string `json:"headRefName"`
	HeadRefOID  string `json:"headRefOid"`
	BaseRefName string `json:"baseRefName"`
	BaseRef     *struct {
		Target *struct {
			OID string `json:"oid"`
		} `json:"target"`
	} `json:"baseRef"`
	ReviewDecision    string    `json:"reviewDecision"`
	IsCrossRepository bool      `json:"isCrossRepository"`
	Mergeable         string    `json:"mergeable"`
	MergeStateStatus  string    `json:"mergeStateStatus"`
	Author            gqlAuthor `json:"author"`
	Labels            struct {
		Nodes []struct{ Name string } `json:"nodes"`
	} `json:"labels"`
	TimelineItems struct {
		Nodes []struct {
			CreatedAt time.Time `json:"createdAt"`
			Label     struct {
				Name string `json:"name"`
			} `json:"label"`
		} `json:"nodes"`
	} `json:"timelineItems"`
	// Its counts ignore itemTypes, so the nodes say whether any exist.
	Readied struct {
		Nodes []struct{} `json:"nodes"`
	} `json:"readied"`
	Reviews struct {
		Nodes []gqlReview `json:"nodes"`
	} `json:"reviews"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				OID           string    `json:"oid"`
				Message       string    `json:"message"`
				AuthoredDate  time.Time `json:"authoredDate"`
				CommittedDate time.Time `json:"committedDate"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
	Comments      gqlComments `json:"comments"`
	ReviewThreads struct {
		TotalCount int               `json:"totalCount"`
		Nodes      []gqlReviewThread `json:"nodes"`
	} `json:"reviewThreads"`
}

func (g *gqlPullRequest) toPR(capLabel string, allComments []Comment, truncated bool, tailFromID int64) PR {
	var baseSHA string
	if g.BaseRef != nil && g.BaseRef.Target != nil {
		baseSHA = g.BaseRef.Target.OID
	}
	pr := PR{
		ID:                 g.ID,
		IsDraft:            g.IsDraft,
		WasReady:           len(g.Readied.Nodes) > 0,
		Number:             g.Number,
		URL:                g.URL,
		Title:              g.Title,
		Body:               g.Body,
		State:              g.State,
		Author:             g.Author.Login,
		AuthorType:         g.Author.Type,
		HeadRef:            g.HeadRefName,
		HeadSHA:            g.HeadRefOID,
		BaseRef:            g.BaseRefName,
		BaseSHA:            baseSHA,
		ReviewDecision:     g.ReviewDecision,
		CrossRepo:          g.IsCrossRepository,
		Mergeable:          g.Mergeable,
		MergeState:         g.MergeStateStatus,
		ThreadsTruncated:   g.ReviewThreads.TotalCount > len(g.ReviewThreads.Nodes) || g.ReviewThreads.TotalCount > maxThreads,
		Comments:           allComments,
		CommentsTruncated:  truncated,
		CommentsTailFromID: tailFromID,
	}
	for _, l := range g.Labels.Nodes {
		pr.Labels = append(pr.Labels, l.Name)
	}
	for _, e := range g.TimelineItems.Nodes {
		if capLabel != "" && strings.EqualFold(e.Label.Name, capLabel) && e.CreatedAt.After(pr.CapLabeledAt) {
			pr.CapLabeledAt = e.CreatedAt
		}
	}
	for _, r := range g.Reviews.Nodes {
		pr.Reviews = append(pr.Reviews, r.review())
	}
	for _, c := range g.Commits.Nodes {
		pr.Commits = append(pr.Commits, Commit{
			SHA:         c.Commit.OID,
			Message:     c.Commit.Message,
			AuthoredAt:  c.Commit.AuthoredDate,
			CommittedAt: c.Commit.CommittedDate,
		})
	}
	for _, t := range g.ReviewThreads.Nodes {
		pr.Threads = append(pr.Threads, t.thread())
	}
	return pr
}

type gqlCommentsResponse struct {
	Repository struct {
		PullRequest *struct {
			Comments gqlComments `json:"comments"`
		} `json:"pullRequest"`
	} `json:"repository"`
}

// Fetch reads a pull request's state for Decide. capLabel names the label
// whose latest addition Decide needs to know.
func Fetch(ctx context.Context, api GraphQL, owner, repo string, number int, capLabel string) (PR, error) {
	var resp struct {
		Repository struct {
			PullRequest *gqlPullRequest `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := api.GraphQL(ctx, query, map[string]any{"owner": owner, "repo": repo, "number": number}, &resp); err != nil {
		return PR{}, err
	}
	g := resp.Repository.PullRequest
	if g == nil {
		return PR{}, fmt.Errorf("pull request %s/%s#%d not found", owner, repo, number)
	}
	allComments, truncated, tailFromID, err := fetchAllComments(ctx, api, owner, repo, number, g.Comments)
	if err != nil {
		return PR{}, err
	}
	return g.toPR(capLabel, allComments, truncated, tailFromID), nil
}

func fetchAllComments(ctx context.Context, api GraphQL, owner, repo string, number int, first gqlComments) ([]Comment, bool, int64, error) {
	seen := map[int64]int{}
	var out []Comment
	appendNodes := func(nodes []gqlComment) {
		for _, n := range nodes {
			c := n.comment()
			if c.DatabaseID > 0 {
				if idx, ok := seen[c.DatabaseID]; ok {
					out[idx] = c
					continue
				}
				seen[c.DatabaseID] = len(out)
			}
			out = append(out, c)
		}
	}
	appendNodes(first.Nodes)
	pageInfo := first.PageInfo
	totalCount := first.TotalCount
	for page := 1; page < maxCommentPages && pageInfo.HasNextPage && pageInfo.EndCursor != ""; page++ {
		var nextResp gqlCommentsResponse
		vars := map[string]any{"owner": owner, "repo": repo, "number": number, "cursor": pageInfo.EndCursor}
		if err := api.GraphQL(ctx, commentsPageQuery, vars, &nextResp); err != nil {
			return nil, false, 0, err
		}
		if nextResp.Repository.PullRequest == nil {
			break
		}
		pageComments := nextResp.Repository.PullRequest.Comments
		if pageComments.TotalCount > totalCount {
			totalCount = pageComments.TotalCount
		}
		appendNodes(pageComments.Nodes)
		pageInfo = pageComments.PageInfo
	}
	truncated := pageInfo.HasNextPage || totalCount > len(out)
	if !truncated {
		return out, false, 0, nil
	}
	if !pageInfo.HasNextPage {
		return out, true, 0, nil
	}
	var tailResp gqlCommentsResponse
	if err := api.GraphQL(ctx, commentsTailQuery, map[string]any{"owner": owner, "repo": repo, "number": number}, &tailResp); err != nil {
		return nil, false, 0, err
	}
	var tailFromID int64
	if tailResp.Repository.PullRequest != nil {
		tailNodes := tailResp.Repository.PullRequest.Comments.Nodes
		if len(tailNodes) > 0 {
			tailFromID = tailNodes[0].id()
		}
		appendNodes(tailNodes)
	}
	return out, true, tailFromID, nil
}
