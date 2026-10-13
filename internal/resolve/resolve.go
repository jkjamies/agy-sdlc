// Package resolve decides when review feedback on an agent's pull request
// starts another fix round. It acts only on open pull requests the App opened
// from its own branches. A thread counts when the owner or CodeRabbit started
// it, it is unresolved, and the last word in it, among those reviewers and the
// agent, isn't the agent's. Comments from anyone else are ignored. After
// MaxRounds fix rounds the pull request is labeled for a person and nothing
// more runs on it, until a new review from the owner: that starts the count
// again and takes the label off.
package resolve

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// RoundTrailer marks the commits of fix rounds, so rounds are counted from
// the pull request itself rather than from stored state.
const RoundTrailer = "Agy-Round:"

// PR is the state of a pull request, as fetched from GitHub.
type PR struct {
	Number    int
	URL       string
	Title     string
	Body      string
	State     string
	Author    string
	HeadRef   string
	HeadSHA   string
	BaseRef   string
	CrossRepo bool
	Labels    []string
	// CapLabeledAt is when the cap label was last added, if ever.
	CapLabeledAt time.Time
	Reviews      []Review
	Commits      []Commit
	Threads      []Thread
}

// Review is one submitted review.
type Review struct {
	Author      string
	State       string
	SubmittedAt time.Time
}

// Commit is one commit on the pull request.
type Commit struct {
	SHA         string
	Message     string
	CommittedAt time.Time
}

// Thread is one review thread. Comments are oldest first: the comment that
// started the thread, then the most recent ones.
type Thread struct {
	ID         string
	IsResolved bool
	Path       string
	Line       int
	Comments   []Comment
	// Pending is filled in by Decide: what the reviewers asked since the
	// agent last answered.
	Pending []Comment
}

// Root is the comment that started the thread, which replies go through.
func (t Thread) Root() Comment {
	if len(t.Comments) == 0 {
		return Comment{}
	}
	return t.Comments[0]
}

// Comment is a review comment.
type Comment struct {
	DatabaseID int64
	Author     string
	Body       string
	CreatedAt  time.Time
}

// Policy says whose feedback counts and when to stop.
type Policy struct {
	Bot          string   // the App's bot login
	Reviewers    []string // logins whose threads count: the owner and CodeRabbit
	Owner        string   // whose new review restarts the round count
	MaxRounds    int
	CapLabel     string // added when the cap is hit, such as "needs-human"
	BranchPrefix string // such as "agy/"
}

// Decision is what to do about a pull request now.
type Decision struct {
	Act     bool     // start fix round Round for Threads
	Cap     bool     // the cap is hit: label the pull request and stop
	Unlabel bool     // the owner reviewed since the cap label went on: take it off
	Round   int      // the round this run would be, from 1
	Threads []Thread // the threads to fix, with Pending filled in
	Reason  string
}

// Decide looks at a pull request and returns what to do.
func Decide(pr PR, p Policy) Decision {
	switch {
	case !strings.EqualFold(pr.State, "OPEN"):
		return Decision{Reason: "the pull request is not open"}
	case !sameLogin(pr.Author, p.Bot):
		return Decision{Reason: "the pull request was not opened by the agent"}
	case pr.CrossRepo:
		return Decision{Reason: "the pull request comes from a fork"}
	case p.BranchPrefix == "" || !strings.HasPrefix(pr.HeadRef, p.BranchPrefix):
		return Decision{Reason: "the pull request is not on an agent branch"}
	}
	labeled := hasLabel(pr.Labels, p.CapLabel)
	if labeled && !lastOwnerReview(pr, p.Owner).After(pr.CapLabeledAt) {
		return Decision{Reason: "the pull request is waiting for a person"}
	}
	var threads []Thread
	for _, t := range pr.Threads {
		if t.IsResolved || !counts(t.Root().Author, p.Reviewers) {
			continue
		}
		if pending := pendingAsks(t, p); len(pending) > 0 {
			t.Pending = pending
			threads = append(threads, t)
		}
	}
	if len(threads) == 0 {
		return Decision{Reason: "no unanswered threads from the reviewers that count"}
	}
	rounds := roundsSinceReset(pr, p.Owner)
	if rounds >= p.MaxRounds {
		return Decision{Cap: true, Threads: threads,
			Reason: fmt.Sprintf("%d fix rounds since %s's last review, and the cap is %d", rounds, p.Owner, p.MaxRounds)}
	}
	return Decision{Act: true, Unlabel: labeled, Round: rounds + 1, Threads: threads,
		Reason: fmt.Sprintf("%d unanswered threads", len(threads))}
}

// pendingAsks returns the reviewers' comments after the agent's last reply,
// or nothing if the agent has the last word. Other people's comments are
// skipped either way.
func pendingAsks(t Thread, p Policy) []Comment {
	var pending []Comment
	for _, c := range t.Comments {
		switch {
		case sameLogin(c.Author, p.Bot):
			pending = nil
		case counts(c.Author, p.Reviewers):
			pending = append(pending, c)
		}
	}
	return pending
}

// lastOwnerReview is when the owner last submitted a review, or zero.
func lastOwnerReview(pr PR, owner string) time.Time {
	var last time.Time
	for _, r := range pr.Reviews {
		if sameLogin(r.Author, owner) && r.SubmittedAt.After(last) {
			last = r.SubmittedAt
		}
	}
	return last
}

// roundsSinceReset counts fix-round commits made after the owner's latest
// review. Without a review from the owner, every fix round counts.
func roundsSinceReset(pr PR, owner string) int {
	reset := lastOwnerReview(pr, owner)
	n := 0
	for _, c := range pr.Commits {
		if isRound(c.Message) && c.CommittedAt.After(reset) {
			n++
		}
	}
	return n
}

func isRound(message string) bool {
	for _, line := range strings.Split(message, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), RoundTrailer) {
			return true
		}
	}
	return false
}

// sameLogin compares logins the way GitHub reports them: REST names an App's
// bot "name[bot]" while GraphQL names it "name".
func sameLogin(a, b string) bool {
	norm := func(s string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "[bot]") }
	return a != "" && norm(a) == norm(b)
}

func counts(author string, reviewers []string) bool {
	for _, r := range reviewers {
		if sameLogin(author, r) {
			return true
		}
	}
	return false
}

func hasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if label != "" && strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// GraphQL is the one call Fetch needs.
type GraphQL interface {
	GraphQL(ctx context.Context, query string, vars map[string]any, out any) error
}

const query = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      number url title body state headRefName headRefOid baseRefName isCrossRepository
      author{login}
      labels(first:50){nodes{name}}
      timelineItems(last:50,itemTypes:[LABELED_EVENT]){nodes{... on LabeledEvent{createdAt label{name}}}}
      reviews(last:100){nodes{author{login} state submittedAt}}
      commits(last:100){nodes{commit{oid message committedDate}}}
      reviewThreads(first:100){nodes{
        id isResolved path line originalLine
        first: comments(first:1){nodes{...c}}
        recent: comments(last:30){nodes{...c}}
      }}
    }
  }
}
fragment c on PullRequestReviewComment { databaseId author{login} body createdAt }`

type gqlComments struct {
	Nodes []struct {
		DatabaseID int64                  `json:"databaseId"`
		Author     struct{ Login string } `json:"author"`
		Body       string                 `json:"body"`
		CreatedAt  time.Time              `json:"createdAt"`
	} `json:"nodes"`
}

// Fetch reads a pull request's state for Decide. capLabel names the label
// whose latest addition Decide needs to know.
func Fetch(ctx context.Context, api GraphQL, owner, repo string, number int, capLabel string) (PR, error) {
	var resp struct {
		Repository struct {
			PullRequest *struct {
				Number            int                    `json:"number"`
				URL               string                 `json:"url"`
				Title             string                 `json:"title"`
				Body              string                 `json:"body"`
				State             string                 `json:"state"`
				HeadRefName       string                 `json:"headRefName"`
				HeadRefOid        string                 `json:"headRefOid"`
				BaseRefName       string                 `json:"baseRefName"`
				IsCrossRepository bool                   `json:"isCrossRepository"`
				Author            struct{ Login string } `json:"author"`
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
				Reviews struct {
					Nodes []struct {
						Author      struct{ Login string } `json:"author"`
						State       string                 `json:"state"`
						SubmittedAt time.Time              `json:"submittedAt"`
					} `json:"nodes"`
				} `json:"reviews"`
				Commits struct {
					Nodes []struct {
						Commit struct {
							OID           string    `json:"oid"`
							Message       string    `json:"message"`
							CommittedDate time.Time `json:"committedDate"`
						} `json:"commit"`
					} `json:"nodes"`
				} `json:"commits"`
				ReviewThreads struct {
					Nodes []struct {
						ID           string      `json:"id"`
						IsResolved   bool        `json:"isResolved"`
						Path         string      `json:"path"`
						Line         *int        `json:"line"`
						OriginalLine *int        `json:"originalLine"`
						First        gqlComments `json:"first"`
						Recent       gqlComments `json:"recent"`
					} `json:"nodes"`
				} `json:"reviewThreads"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := api.GraphQL(ctx, query, map[string]any{"owner": owner, "repo": repo, "number": number}, &resp); err != nil {
		return PR{}, err
	}
	g := resp.Repository.PullRequest
	if g == nil {
		return PR{}, fmt.Errorf("pull request %s/%s#%d not found", owner, repo, number)
	}
	pr := PR{Number: g.Number, URL: g.URL, Title: g.Title, Body: g.Body, State: g.State, Author: g.Author.Login,
		HeadRef: g.HeadRefName, HeadSHA: g.HeadRefOid, BaseRef: g.BaseRefName, CrossRepo: g.IsCrossRepository}
	for _, l := range g.Labels.Nodes {
		pr.Labels = append(pr.Labels, l.Name)
	}
	for _, e := range g.TimelineItems.Nodes {
		if capLabel != "" && strings.EqualFold(e.Label.Name, capLabel) && e.CreatedAt.After(pr.CapLabeledAt) {
			pr.CapLabeledAt = e.CreatedAt
		}
	}
	for _, r := range g.Reviews.Nodes {
		pr.Reviews = append(pr.Reviews, Review{Author: r.Author.Login, State: r.State, SubmittedAt: r.SubmittedAt})
	}
	for _, c := range g.Commits.Nodes {
		pr.Commits = append(pr.Commits, Commit{SHA: c.Commit.OID, Message: c.Commit.Message, CommittedAt: c.Commit.CommittedDate})
	}
	for _, t := range g.ReviewThreads.Nodes {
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
				if !seen[c.DatabaseID] {
					seen[c.DatabaseID] = true
					th.Comments = append(th.Comments, Comment{DatabaseID: c.DatabaseID, Author: c.Author.Login, Body: c.Body, CreatedAt: c.CreatedAt})
				}
			}
		}
		pr.Threads = append(pr.Threads, th)
	}
	return pr, nil
}
