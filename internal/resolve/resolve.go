// Package resolve decides when review feedback on an agent's pull request
// starts another fix round. It acts only on open pull requests the App opened
// from its own branches. A thread counts when the owner or CodeRabbit started
// it, it is unresolved, and the agent hasn't answered it yet, or the owner
// replied after the agent did. Comments from anyone else are ignored, and so
// are bots' replies to the agent, so an acknowledgement can't start a round.
// After MaxRounds fix rounds the pull request is labeled for a person and
// nothing more runs on it, until a new review from the owner: that starts the
// count again and takes the label off.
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
	ID        string // the GraphQL node ID, which marking it ready needs
	IsDraft   bool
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
	// ThreadsTruncated means the pull request has more review threads than
	// Fetch reads, so some could be missing.
	ThreadsTruncated bool
	// Comments are the most recent comments on the pull request itself.
	Comments []Comment
}

// Review is one submitted review.
type Review struct {
	Author      string
	State       string
	SubmittedAt time.Time
	Commit      string // the commit reviewed
}

// Commit is one commit on the pull request. AuthoredAt survives a rebase,
// unlike the commit date, so "Update branch" doesn't make old rounds new.
type Commit struct {
	SHA         string
	Message     string
	AuthoredAt  time.Time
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

// Comment is a review comment, or a comment on the pull request itself.
type Comment struct {
	DatabaseID int64
	Author     string
	Body       string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Policy says whose feedback counts and when to stop.
type Policy struct {
	Bot       string   // the App's bot login
	Reviewers []string // whose threads count: the owner and CodeRabbit
	// FollowUps are whose replies reopen a thread the agent answered: people,
	// not bots, since a bot acknowledging a fix would otherwise start a round.
	FollowUps    []string
	Owner        string // whose new review restarts the round count
	MaxRounds    int
	CapLabel     string // added when the cap is hit, such as "needs-human"
	BranchPrefix string // such as "agy/"
	// HandoffMarker tags the bot's handoff comments, so one isn't posted twice.
	HandoffMarker string
	// ReviewBot is the code reviewer a draft waits for, CodeRabbit, by its
	// login. Without one, a draft goes ready as soon as nothing is left to
	// fix. Grace is how long to wait for its review of a new head before
	// going ready without it, as of Now.
	ReviewBot string
	Grace     time.Duration
	Now       time.Time
}

// Decision is what to do about a pull request now.
type Decision struct {
	Act     bool // start a fix round for Threads
	Cap     bool // hand the pull request to a person and stop
	Unlabel bool // the owner reviewed since the cap label went on: take it off
	// Promote takes a draft out of draft and asks the owner to review it,
	// saying why in Note.
	Promote bool
	Note    string
	// Round counts fix rounds since the owner's last review, this one
	// included. Seq numbers this round over the pull request's whole life,
	// for its trailer and its task ID.
	Round   int
	Seq     int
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
	ownerAt := lastOwnerReview(pr, p.Owner)
	labeled := hasLabel(pr.Labels, p.CapLabel)
	if labeled && !ownerAt.After(pr.CapLabeledAt) {
		return Decision{Reason: "the pull request is waiting for a person"}
	}
	if pr.ThreadsTruncated {
		return handOff(pr, p, ownerAt, nil, "the pull request has more review threads than the resolver reads")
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
		if pr.IsDraft {
			return promoteOrWait(pr, p)
		}
		return Decision{Reason: "no unanswered threads from the reviewers that count"}
	}
	rounds, total, _ := countRounds(pr, ownerAt)
	if rounds >= p.MaxRounds {
		d := handOff(pr, p, ownerAt, threads,
			fmt.Sprintf("%d fix rounds since %s's last review, and the cap is %d", rounds, p.Owner, p.MaxRounds))
		// A draft handed to a person goes ready, so it reaches their reviews.
		d.Promote = d.Cap && pr.IsDraft
		return d
	}
	return Decision{Act: true, Unlabel: labeled, Round: rounds + 1, Seq: total + 1, Threads: threads,
		Reason: fmt.Sprintf("%d unanswered threads", len(threads))}
}

// What the review bot last did with a pull request's head.
type reviewState int

const (
	reviewPending reviewState = iota
	reviewDone
	reviewSkipped
	reviewLimited
)

// CodeRabbit marks the summary comment it keeps on a pull request, and
// edits in place, with what it last did.
const (
	summaryMark = "auto-generated comment: summarize by coderabbit.ai"
	skipMark    = "auto-generated comment: skip review by coderabbit.ai"
	limitMark   = "auto-generated comment: rate limited by coderabbit.ai"
)

// reviewOf reads what the review bot last did with the pull request's
// head: a review of that very commit, as paid plans post; or its summary
// comment, edited since the head was pushed, which says whether it
// reviewed, skipped or was rate-limited.
func reviewOf(pr PR, bot string) reviewState {
	for _, r := range pr.Reviews {
		if sameLogin(r.Author, bot) && r.Commit != "" && r.Commit == pr.HeadSHA {
			return reviewDone
		}
	}
	var summary *Comment
	for i := range pr.Comments {
		c := &pr.Comments[i]
		if sameLogin(c.Author, bot) && strings.Contains(c.Body, summaryMark) && (summary == nil || c.UpdatedAt.After(summary.UpdatedAt)) {
			summary = c
		}
	}
	if summary == nil || summary.UpdatedAt.Before(headAt(pr)) {
		return reviewPending
	}
	switch {
	case strings.Contains(summary.Body, skipMark):
		return reviewSkipped
	case strings.Contains(summary.Body, limitMark):
		return reviewLimited
	}
	return reviewDone
}

// headAt is when the head commit was committed, or zero if it isn't among
// the commits read.
func headAt(pr PR) time.Time {
	for _, c := range pr.Commits {
		if c.SHA == pr.HeadSHA {
			return c.CommittedAt
		}
	}
	return time.Time{}
}

// The CLI review was clean before the pull request was opened, and before
// every fix round was pushed; the notes say so when it was the only review.
const cliClean = "The CodeRabbit CLI review before this was pushed was clean."

// promoteOrWait decides about a draft with nothing left to fix: ready for
// review once the review bot's review of its head is in, or once it is
// clear that none is coming; otherwise wait for it.
func promoteOrWait(pr PR, p Policy) Decision {
	head := pr.HeadSHA
	if len(head) > 7 {
		head = head[:7]
	}
	if p.ReviewBot == "" {
		return Decision{Promote: true, Reason: "no review bot to wait for", Note: "Nothing is left to fix. " + cliClean}
	}
	switch reviewOf(pr, p.ReviewBot) {
	case reviewDone:
		return Decision{Promote: true, Reason: "CodeRabbit's review of " + head + " is clean",
			Note: "CodeRabbit's review of " + head + " is clean, with nothing left to fix."}
	case reviewSkipped:
		return Decision{Promote: true, Reason: "CodeRabbit skipped its review of " + head,
			Note: "CodeRabbit skipped this pull request: it doesn't review ones opened by bots, or drafts, unless set to. " + cliClean}
	case reviewLimited:
		return Decision{Promote: true, Reason: "CodeRabbit's review of " + head + " was rate-limited",
			Note: "CodeRabbit's review of " + head + " was rate-limited. " + cliClean}
	}
	at := headAt(pr)
	if at.IsZero() || p.Now.Sub(at) >= p.Grace {
		return Decision{Promote: true, Reason: "no review from CodeRabbit of " + head,
			Note: fmt.Sprintf("CodeRabbit hasn't reviewed %s within %s. %s", head, p.Grace, cliClean)}
	}
	return Decision{Reason: "waiting for CodeRabbit's review of " + head}
}

// handOff is a Cap decision, unless the bot already handed the pull request
// off and nothing has happened since: no review from the owner, no round.
func handOff(pr PR, p Policy, ownerAt time.Time, threads []Thread, reason string) Decision {
	_, _, lastRound := countRounds(pr, ownerAt)
	if at := lastHandoff(pr, p); !at.IsZero() && at.After(ownerAt) && at.After(lastRound) {
		return Decision{Reason: "already handed to a person: " + reason}
	}
	return Decision{Cap: true, Threads: threads, Reason: reason}
}

// pendingAsks returns what reviewers asked that the agent hasn't answered.
// Before the agent's first reply that is every reviewer's comment; after a
// reply, only follow-ups from people count. Other comments are skipped.
func pendingAsks(t Thread, p Policy) []Comment {
	var pending []Comment
	answered := false
	for _, c := range t.Comments {
		switch {
		case sameLogin(c.Author, p.Bot):
			pending, answered = nil, true
		case answered && counts(c.Author, p.FollowUps):
			pending = append(pending, c)
		case !answered && counts(c.Author, p.Reviewers):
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

// countRounds counts fix-round commits: since the owner's last review, and
// in total. It also returns when the latest one was authored.
func countRounds(pr PR, ownerAt time.Time) (since, total int, last time.Time) {
	for _, c := range pr.Commits {
		if !isRound(c.Message) {
			continue
		}
		total++
		if c.AuthoredAt.After(ownerAt) {
			since++
		}
		if c.AuthoredAt.After(last) {
			last = c.AuthoredAt
		}
	}
	return since, total, last
}

// lastHandoff is when the bot last posted a handoff comment, or zero.
func lastHandoff(pr PR, p Policy) time.Time {
	var last time.Time
	for _, c := range pr.Comments {
		if p.HandoffMarker != "" && sameLogin(c.Author, p.Bot) && strings.Contains(c.Body, p.HandoffMarker) && c.CreatedAt.After(last) {
			last = c.CreatedAt
		}
	}
	return last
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

func counts(author string, logins []string) bool {
	for _, l := range logins {
		if sameLogin(author, l) {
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

// maxThreads is how many review threads Fetch reads. A pull request with
// more is handed to a person rather than decided on a partial view.
const maxThreads = 100

const query = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      id isDraft number url title body state headRefName headRefOid baseRefName isCrossRepository
      author{login}
      labels(first:50){nodes{name}}
      timelineItems(last:50,itemTypes:[LABELED_EVENT]){nodes{... on LabeledEvent{createdAt label{name}}}}
      reviews(last:100){nodes{author{login} state submittedAt commit{oid}}}
      commits(last:100){nodes{commit{oid message authoredDate committedDate}}}
      comments(last:50){nodes{databaseId author{login} body createdAt updatedAt}}
      reviewThreads(first:100){totalCount nodes{
        id isResolved path line originalLine
        first: comments(first:1){nodes{...c}}
        recent: comments(last:30){nodes{...c}}
      }}
    }
  }
}
fragment c on PullRequestReviewComment { databaseId author{login} body createdAt updatedAt }`

type gqlComments struct {
	Nodes []gqlComment `json:"nodes"`
}

type gqlComment struct {
	DatabaseID int64                  `json:"databaseId"`
	Author     struct{ Login string } `json:"author"`
	Body       string                 `json:"body"`
	CreatedAt  time.Time              `json:"createdAt"`
	UpdatedAt  time.Time              `json:"updatedAt"`
}

func (c gqlComment) comment() Comment {
	return Comment{DatabaseID: c.DatabaseID, Author: c.Author.Login, Body: c.Body, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

// Fetch reads a pull request's state for Decide. capLabel names the label
// whose latest addition Decide needs to know.
func Fetch(ctx context.Context, api GraphQL, owner, repo string, number int, capLabel string) (PR, error) {
	var resp struct {
		Repository struct {
			PullRequest *struct {
				ID                string                 `json:"id"`
				IsDraft           bool                   `json:"isDraft"`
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
						Commit      *struct {
							OID string `json:"oid"`
						} `json:"commit"`
					} `json:"nodes"`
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
					TotalCount int `json:"totalCount"`
					Nodes      []struct {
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
	pr := PR{ID: g.ID, IsDraft: g.IsDraft, Number: g.Number, URL: g.URL, Title: g.Title, Body: g.Body, State: g.State, Author: g.Author.Login,
		HeadRef: g.HeadRefName, HeadSHA: g.HeadRefOid, BaseRef: g.BaseRefName, CrossRepo: g.IsCrossRepository,
		ThreadsTruncated: g.ReviewThreads.TotalCount > len(g.ReviewThreads.Nodes) || g.ReviewThreads.TotalCount > maxThreads}
	for _, l := range g.Labels.Nodes {
		pr.Labels = append(pr.Labels, l.Name)
	}
	for _, e := range g.TimelineItems.Nodes {
		if capLabel != "" && strings.EqualFold(e.Label.Name, capLabel) && e.CreatedAt.After(pr.CapLabeledAt) {
			pr.CapLabeledAt = e.CreatedAt
		}
	}
	for _, r := range g.Reviews.Nodes {
		rv := Review{Author: r.Author.Login, State: r.State, SubmittedAt: r.SubmittedAt}
		if r.Commit != nil {
			rv.Commit = r.Commit.OID
		}
		pr.Reviews = append(pr.Reviews, rv)
	}
	for _, c := range g.Commits.Nodes {
		pr.Commits = append(pr.Commits, Commit{SHA: c.Commit.OID, Message: c.Commit.Message, AuthoredAt: c.Commit.AuthoredDate, CommittedAt: c.Commit.CommittedDate})
	}
	for _, c := range g.Comments.Nodes {
		pr.Comments = append(pr.Comments, c.comment())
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
					th.Comments = append(th.Comments, c.comment())
				}
			}
		}
		pr.Threads = append(pr.Threads, th)
	}
	return pr, nil
}
