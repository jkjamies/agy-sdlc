package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Check is one of a pull request head's checks, as GitHub reports it: a
// check run, such as a GitHub Actions job, or a commit status. What it says
// of itself is the CI's text, untrusted.
type Check struct {
	Name  string // a check run's name, or a status's context
	State string // CheckRunning, CheckFailed or CheckDone
	// Summary is what it says of itself: a check run's title and summary,
	// then its first annotations, the lines its errors point at, or a
	// status's description.
	Summary string
	URL     string // where its details are
	By      string // the App or account that reports it, such as github-actions
}

// What a check's state is.
const (
	CheckRunning = "running" // queued or in progress, or expected and not yet reported
	CheckFailed  = "failed"  // failed or timed out, failed to start, or wants an action
	CheckDone    = "done"    // finished otherwise: passed, neutral, skipped or cancelled
)

// ErrChecksUnread says a head's checks weren't read, as the resolver reads
// them. The pull request is then decided as one with none.
var ErrChecksUnread = errors.New("the head's checks weren't read")

// maxChecks is how many of a head's checks FetchChecks reads. A head with
// more is taken as one whose checks weren't read. maxAnnotations is how many
// of a check run's annotations it reads: a failure's first ones say most.
const (
	maxChecks      = 100
	maxAnnotations = 10
)

const checksQuery = `query($owner:String!,$repo:String!,$head:GitObjectID!){
  repository(owner:$owner,name:$repo){
    object(oid:$head){... on Commit{statusCheckRollup{contexts(first:100){totalCount nodes{
      __typename
      ... on CheckRun{name status conclusion title summary detailsUrl checkSuite{app{slug}}
        annotations(first:10){nodes{path message annotationLevel location{start{line}}}}}
      ... on StatusContext{context state description targetUrl creator{login}}
    }}}}}
  }
}`

// gqlCheck is a check run or a commit status, by its __typename.
type gqlCheck struct {
	Type       string `json:"__typename"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Title      string `json:"title"`
	Summary    string `json:"summary"`
	DetailsURL string `json:"detailsUrl"`
	CheckSuite struct {
		App struct {
			Slug string `json:"slug"`
		} `json:"app"`
	} `json:"checkSuite"`
	Annotations struct {
		Nodes []struct {
			Path     string `json:"path"`
			Message  string `json:"message"`
			Level    string `json:"annotationLevel"`
			Location struct {
				Start struct {
					Line int `json:"line"`
				} `json:"start"`
			} `json:"location"`
		} `json:"nodes"`
	} `json:"annotations"`
	Context     string `json:"context"`
	State       string `json:"state"`
	Description string `json:"description"`
	TargetURL   string `json:"targetUrl"`
	Creator     struct {
		Login string `json:"login"`
	} `json:"creator"`
}

func (g gqlCheck) check() Check {
	if g.Type == "StatusContext" {
		c := Check{Name: g.Context, Summary: g.Description, URL: g.TargetURL, By: g.Creator.Login}
		switch g.State {
		case "SUCCESS":
			c.State = CheckDone
		case "FAILURE", "ERROR":
			c.State = CheckFailed
		default: // PENDING, or EXPECTED: required, and not yet reported
			c.State = CheckRunning
		}
		return c
	}
	summary := []string{g.Title, g.Summary}
	for i, a := range g.Annotations.Nodes {
		if i == maxAnnotations {
			break
		}
		where := a.Path
		if a.Location.Start.Line > 0 {
			where = fmt.Sprintf("%s:%d", a.Path, a.Location.Start.Line)
		}
		summary = append(summary, fmt.Sprintf("%s %s: %s", strings.ToLower(a.Level), where, a.Message))
	}
	c := Check{Name: g.Name, Summary: strings.TrimSpace(strings.Join(summary, "\n")), URL: g.DetailsURL, By: g.CheckSuite.App.Slug}
	switch {
	case g.Status != "COMPLETED":
		c.State = CheckRunning
	case g.Conclusion == "FAILURE" || g.Conclusion == "TIMED_OUT" || g.Conclusion == "STARTUP_FAILURE" || g.Conclusion == "ACTION_REQUIRED":
		c.State = CheckFailed
	default:
		c.State = CheckDone
	}
	return c
}

// FetchChecks reads the checks of a pull request's head, the commit Fetch
// read it at, so the two agree though the branch moves between them. It is
// a query apart from Fetch's, since reading check runs and commit statuses
// takes permissions of the App's own, which GitHub refuses to an App made
// before it needed them: the caller then decides without them.
func FetchChecks(ctx context.Context, api GraphQL, owner, repo string, number int, head string) ([]Check, error) {
	var resp struct {
		Repository struct {
			Object *struct {
				Rollup *struct {
					Contexts struct {
						TotalCount int        `json:"totalCount"`
						Nodes      []gqlCheck `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"object"`
		} `json:"repository"`
	}
	if err := api.GraphQL(ctx, checksQuery, map[string]any{"owner": owner, "repo": repo, "head": head}, &resp); err != nil {
		return nil, err
	}
	commit := resp.Repository.Object
	if commit == nil {
		return nil, fmt.Errorf("%s/%s#%d's head %s isn't there to read the checks of", owner, repo, number, short(head))
	}
	if commit.Rollup == nil {
		return nil, nil
	}
	contexts := commit.Rollup.Contexts
	if contexts.TotalCount > len(contexts.Nodes) || contexts.TotalCount > maxChecks {
		return nil, fmt.Errorf("%w: %s/%s#%d's head has %d checks, more than the %d read", ErrChecksUnread, owner, repo, number, contexts.TotalCount, maxChecks)
	}
	checks := make([]Check, 0, len(contexts.Nodes))
	for _, n := range contexts.Nodes {
		checks = append(checks, n.check())
	}
	return checks, nil
}

// counted reports whether a check counts for the pull request: one the
// repo config doesn't ignore, and not the review bot's own, whose review
// Decide waits for in its own way.
func counted(c Check, p Policy) bool {
	if p.ReviewBot != "" && sameLogin(c.By, p.ReviewBot) {
		return false
	}
	for _, name := range p.IgnoreChecks {
		if strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(c.Name)) {
			return false
		}
	}
	return true
}

// checksIn is the pull request's counted checks in state.
func checksIn(pr PR, p Policy, state string) []Check {
	var in []Check
	for _, c := range pr.Checks {
		if c.State == state && counted(c, p) {
			in = append(in, c)
		}
	}
	return in
}

// maxChecksARound is how many failing checks a fix round takes up. Many
// failing at once usually share a cause, and the rest wait for the next
// round, if they still fail.
const maxChecksARound = 10

// failingChecks are the head's counted checks that failed and that the
// agent hasn't answered on this head, the first maxChecksARound of them.
func failingChecks(pr PR, p Policy) []Check {
	var out []Check
	for _, c := range checksIn(pr, p, CheckFailed) {
		if len(out) == maxChecksARound {
			break
		}
		if !answered(c, pr, p) {
			out = append(out, c)
		}
	}
	return out
}

// answered reports whether the agent answered a check on the head: by the
// publisher's record, or by its comment, tagged with the check's marker.
func answered(c Check, pr PR, p Policy) bool {
	for _, name := range p.AnsweredChecks {
		if strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(c.Name)) {
			return true
		}
	}
	if p.CheckMarker == nil {
		return false
	}
	_, ok := postedAt(pr, p, p.CheckMarker(c.Name))
	return ok
}

// checkNames names checks in a line: up to three, then how many more.
func checkNames(checks []Check) string {
	var names []string
	for i, c := range checks {
		if i == 3 {
			names = append(names, fmt.Sprintf("%d more", len(checks)-3))
			break
		}
		names = append(names, strings.Join(strings.Fields(c.Name), " "))
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// short is a commit's SHA as a person reads it.
func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
