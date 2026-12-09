package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
)

// PR is a pull request to open. A draft stays one until its reviews are
// clean.
type PR struct {
	Owner, Repo string
	Head, Base  string
	Title, Body string
	Draft       bool
}

// Opened is a pull request on GitHub, and whether GitHub says it is a draft.
type Opened struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Draft  bool   `json:"draft"`
}

// OpenPR opens the pull request. Requesting reviews is a separate step,
// RequestReview, so a failure there can be retried on its own.
func OpenPR(ctx context.Context, api API, pr PR) (Opened, error) {
	var resp struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Draft   bool   `json:"draft"`
	}
	body := map[string]any{"title": pr.Title, "head": pr.Head, "base": pr.Base, "body": pr.Body, "draft": pr.Draft}
	if err := api.Do(ctx, "POST", fmt.Sprintf("/repos/%s/%s/pulls", pr.Owner, pr.Repo), body, &resp); err != nil {
		return Opened{}, fmt.Errorf("open the pull request: %w", err)
	}
	return Opened{Number: resp.Number, URL: resp.HTMLURL, Draft: resp.Draft}, nil
}

// NoDrafts reports whether opening a draft failed because the repository
// can't have drafts, as private repositories on some plans can't.
func NoDrafts(err error) bool {
	var gh *githubapp.Error
	if errors.As(err, &gh) && gh.Status == 422 && strings.Contains(strings.ToLower(gh.Body), "draft pull requests are not supported") {
		return true
	}
	var gql *githubapp.GraphQLError
	return errors.As(err, &gql) && strings.Contains(strings.ToLower(gql.Message), "draft pull requests are not supported")
}

// FindPR returns the open pull request from branch, in the same repo, if
// there is one: one an earlier attempt opened before it could record it.
func FindPR(ctx context.Context, api API, owner, repo, branch string) (Opened, bool, error) {
	var prs []struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		Draft   bool   `json:"draft"`
		Head    struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls?state=open&head=%s", owner, repo, url.QueryEscape(owner+":"+branch))
	if err := api.Do(ctx, "GET", path, nil, &prs); err != nil {
		return Opened{}, false, fmt.Errorf("look for an open pull request from %s: %w", branch, err)
	}
	for _, pr := range prs {
		if pr.Head.Ref == branch {
			return Opened{Number: pr.Number, URL: pr.HTMLURL, Draft: pr.Draft}, true, nil
		}
	}
	return Opened{}, false, nil
}

// GraphQL is the call marking a pull request ready needs.
type GraphQL interface {
	GraphQL(ctx context.Context, query string, vars map[string]any, out any) error
}

// ResolveThread marks a review thread resolved, by its GraphQL node ID:
// GitHub offers this only through GraphQL. Resolving one that is resolved
// already changes nothing.
func ResolveThread(ctx context.Context, api GraphQL, threadID string) error {
	const m = `mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}`
	var out struct {
		ResolveReviewThread struct {
			Thread struct {
				IsResolved bool `json:"isResolved"`
			} `json:"thread"`
		} `json:"resolveReviewThread"`
	}
	if err := api.GraphQL(ctx, m, map[string]any{"id": threadID}, &out); err != nil {
		return fmt.Errorf("resolve the thread: %w", err)
	}
	if !out.ResolveReviewThread.Thread.IsResolved {
		return errors.New("the thread is still unresolved")
	}
	return nil
}

// MarkReady takes a draft out of draft, by its GraphQL node ID: GitHub
// offers this only through GraphQL.
func MarkReady(ctx context.Context, api GraphQL, nodeID string) error {
	const m = `mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){pullRequest{isDraft}}}`
	var out struct {
		MarkPullRequestReadyForReview struct {
			PullRequest struct {
				IsDraft bool `json:"isDraft"`
			} `json:"pullRequest"`
		} `json:"markPullRequestReadyForReview"`
	}
	if err := api.GraphQL(ctx, m, map[string]any{"id": nodeID}, &out); err != nil {
		return fmt.Errorf("mark the pull request ready: %w", err)
	}
	if out.MarkPullRequestReadyForReview.PullRequest.IsDraft {
		return errors.New("the pull request is still a draft")
	}
	return nil
}

// MarkDraft converts a pull request back to a draft, by its GraphQL node ID:
// GitHub offers this only through GraphQL.
func MarkDraft(ctx context.Context, api GraphQL, nodeID string) error {
	const m = `mutation($id:ID!){convertPullRequestToDraft(input:{pullRequestId:$id}){pullRequest{isDraft}}}`
	var out struct {
		ConvertPullRequestToDraft struct {
			PullRequest struct {
				IsDraft bool `json:"isDraft"`
			} `json:"pullRequest"`
		} `json:"convertPullRequestToDraft"`
	}
	if err := api.GraphQL(ctx, m, map[string]any{"id": nodeID}, &out); err != nil {
		return fmt.Errorf("convert the pull request to a draft: %w", err)
	}
	if !out.ConvertPullRequestToDraft.PullRequest.IsDraft {
		return errors.New("the pull request is still ready for review")
	}
	return nil
}

const draftQuery = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      id isDraft headRefOid
      readied: timelineItems(first:1,itemTypes:[READY_FOR_REVIEW_EVENT,CONVERT_TO_DRAFT_EVENT]){nodes{__typename}}
    }
  }
}`

// EnsureDraft converts pull request #number back to a draft when it is
// currently ready for review. One that is already a draft is left alone.
func EnsureDraft(ctx context.Context, api GraphQL, owner, repo string, number int) error {
	_, err := EnsureDraftState(ctx, api, owner, repo, number)
	return err
}

// EnsureDraftState converts pull request #number back to a draft when it is
// currently ready for review and returns its GraphQL node ID when this call
// converted it from ready to draft (or "" when it was already a draft).
func EnsureDraftState(ctx context.Context, api GraphQL, owner, repo string, number int) (string, error) {
	var out struct {
		Repository struct {
			PullRequest *struct {
				ID      string `json:"id"`
				IsDraft bool   `json:"isDraft"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := api.GraphQL(ctx, draftQuery, map[string]any{"owner": owner, "repo": repo, "number": number}, &out); err != nil {
		return "", fmt.Errorf("read whether #%d is a draft: %w", number, err)
	}
	pr := out.Repository.PullRequest
	switch {
	case pr == nil:
		return "", fmt.Errorf("pull request #%d not found", number)
	case pr.IsDraft:
		return "", nil
	}
	if err := MarkDraft(ctx, api, pr.ID); err != nil {
		return "", err
	}
	return pr.ID, nil
}

// readyFirstDraft takes a pull request out of draft if it is still the
// draft it opened as. One that has been ready before is a draft by
// someone's choice, and stays one.
func readyFirstDraft(ctx context.Context, api GraphQL, owner, repo string, number int) error {
	var out struct {
		Repository struct {
			PullRequest *struct {
				ID      string `json:"id"`
				IsDraft bool   `json:"isDraft"`
				// Its counts ignore itemTypes, so the nodes say whether any exist.
				Readied struct {
					Nodes []struct{} `json:"nodes"`
				} `json:"readied"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := api.GraphQL(ctx, draftQuery, map[string]any{"owner": owner, "repo": repo, "number": number}, &out); err != nil {
		return fmt.Errorf("read whether #%d is a draft: %w", number, err)
	}
	pr := out.Repository.PullRequest
	switch {
	case pr == nil:
		return fmt.Errorf("pull request #%d not found", number)
	case !pr.IsDraft || len(pr.Readied.Nodes) > 0:
		return nil
	}
	return MarkReady(ctx, api, pr.ID)
}

// Comment posts a comment on a pull request or issue. The caller defuses
// and scans the text.
func Comment(ctx context.Context, api API, owner, repo string, number int, body string) error {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, number)
	if err := api.Do(ctx, "POST", path, map[string]any{"body": body}, nil); err != nil {
		return fmt.Errorf("comment on #%d: %w", number, err)
	}
	return nil
}

// AgentLabel marks every pull request the agent opens, so a list of them
// can be filtered for its work.
const AgentLabel = "agent-authored"

// AddLabel puts label on an issue or pull request. GitHub creates the label
// if the repository doesn't have it yet.
func AddLabel(ctx context.Context, api API, owner, repo string, number int, label string) error {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/labels", owner, repo, number)
	if err := api.Do(ctx, "POST", path, map[string]any{"labels": []string{label}}, nil); err != nil {
		return fmt.Errorf("add label %s to #%d: %w", label, number, err)
	}
	return nil
}

// RequestReview asks people and teams to review a pull request. A reviewer
// written org/team is a team, and it must belong to owner, the
// repository's organization: GitHub looks a team up there by its slug
// alone, so another organization's would ask the wrong team or fail. That
// is refused before anything is asked. With none to ask, it does nothing.
func RequestReview(ctx context.Context, api API, owner, repo string, number int, reviewers []string) error {
	users, teams := []string{}, []string{}
	for _, r := range reviewers {
		org, team, ok := strings.Cut(r, "/")
		switch {
		case ok && !strings.EqualFold(org, owner):
			return fmt.Errorf("request review on #%d: %s is a team of %s, but GitHub asks only teams of %s, which owns the repository", number, r, org, owner)
		case ok:
			teams = append(teams, team)
		case r != "":
			users = append(users, r)
		}
	}
	if len(users)+len(teams) == 0 {
		return nil
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/requested_reviewers", owner, repo, number)
	if err := api.Do(ctx, "POST", path, map[string]any{"reviewers": users, "team_reviewers": teams}, nil); err != nil {
		return fmt.Errorf("request review on #%d: %w", number, err)
	}
	return nil
}

var refName = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// OnBranch reports whether commit sha is on branch: its tip or an ancestor.
func OnBranch(ctx context.Context, api API, owner, repo, branch, sha string) (bool, error) {
	if !shaPattern.MatchString(sha) {
		return false, fmt.Errorf("%q is not a full commit SHA", sha)
	}
	if !refName.MatchString(branch) || strings.Contains(branch, "..") {
		return false, fmt.Errorf("%q is not a plain branch name", branch)
	}
	var cmp struct {
		Status string `json:"status"`
	}
	path := fmt.Sprintf("/repos/%s/%s/compare/%s...%s?per_page=1", owner, repo, sha, branch)
	if err := api.Do(ctx, "GET", path, nil, &cmp); err != nil {
		return false, fmt.Errorf("compare %s with %s: %w", short(sha), branch, err)
	}
	// The status describes the branch relative to the commit.
	return cmp.Status == "ahead" || cmp.Status == "identical", nil
}

// Behind reports whether headSHA does not yet contain baseSHA, using GitHub's
// commit comparison endpoint so draft pull requests and repositories without
// strict status-check rules report behind-base state deterministically.
func Behind(ctx context.Context, api API, owner, repo, baseSHA, headSHA string) (bool, error) {
	if !shaPattern.MatchString(baseSHA) {
		return false, fmt.Errorf("base %q is not a full commit SHA", baseSHA)
	}
	if !shaPattern.MatchString(headSHA) {
		return false, fmt.Errorf("head %q is not a full commit SHA", headSHA)
	}
	if baseSHA == headSHA {
		return false, nil
	}
	var cmp struct {
		Status   string `json:"status"`
		BehindBy int    `json:"behind_by"`
	}
	path := fmt.Sprintf("/repos/%s/%s/compare/%s...%s?per_page=1", owner, repo, baseSHA, headSHA)
	if err := api.Do(ctx, "GET", path, nil, &cmp); err != nil {
		return false, fmt.Errorf("compare %s with %s: %w", short(baseSHA), short(headSHA), err)
	}
	return cmp.BehindBy > 0 || strings.EqualFold(cmp.Status, "behind") || strings.EqualFold(cmp.Status, "diverged"), nil
}

// RequiresCurrent reports whether a pull request into branch merges only
// once it is current with it: a ruleset's required status checks with their
// strict policy on it, or its classic branch protection's. GitHub's BEHIND
// alone doesn't say that the repository requires it. Classic protection is
// read through its own endpoint, which GitHub serves only with the App's
// Administration read permission: without it, an error says it can't
// tell.
func RequiresCurrent(ctx context.Context, api API, owner, repo, branch string) (bool, error) {
	if !refName.MatchString(branch) || strings.Contains(branch, "..") {
		return false, fmt.Errorf("%q is not a plain branch name", branch)
	}
	var rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			Strict bool `json:"strict_required_status_checks_policy"`
		} `json:"parameters"`
	}
	if err := api.Do(ctx, "GET", fmt.Sprintf("/repos/%s/%s/rules/branches/%s", owner, repo, url.PathEscape(branch)), nil, &rules); err != nil {
		return false, fmt.Errorf("the rules for %s: %w", branch, err)
	}
	for _, r := range rules {
		if r.Type == "required_status_checks" && r.Parameters.Strict {
			return true, nil
		}
	}
	var protection struct {
		RequiredStatusChecks *struct {
			Strict bool `json:"strict"`
		} `json:"required_status_checks"`
	}
	err := api.Do(ctx, "GET", fmt.Sprintf("/repos/%s/%s/branches/%s/protection", owner, repo, url.PathEscape(branch)), nil, &protection)
	var gh *githubapp.Error
	switch {
	case errors.As(err, &gh) && gh.Status == http.StatusNotFound:
		// GitHub's answer for a branch with no classic protection.
		return false, nil
	case err != nil:
		return false, fmt.Errorf("the branch protection of %s: %w", branch, err)
	}
	return protection.RequiredStatusChecks != nil && protection.RequiredStatusChecks.Strict, nil
}

// UpdateBranch asks GitHub to bring a pull request's branch up to date with
// its base, by merging the base into it, never by a rewrite, and only while
// the branch is still at head.
func UpdateBranch(ctx context.Context, api API, owner, repo string, number int, head string) error {
	if !shaPattern.MatchString(head) {
		return fmt.Errorf("%q is not a full commit SHA", head)
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/update-branch", owner, repo, number)
	return api.Do(ctx, "PUT", path, map[string]any{"expected_head_sha": head}, nil)
}

// Reply answers a review thread, through the comment that started it.
func Reply(ctx context.Context, api API, owner, repo string, number int, commentID int64, body string) error {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/comments/%d/replies", owner, repo, number, commentID)
	return api.Do(ctx, "POST", path, map[string]any{"body": body}, nil)
}

func labelAndAssign(ctx context.Context, api API, base, label, assignee string) error {
	if err := api.Do(ctx, "POST", base+"/labels", map[string]any{"labels": []string{label}}, nil); err != nil {
		return fmt.Errorf("add label %s: %w", label, err)
	}
	if assignee != "" {
		if err := api.Do(ctx, "POST", base+"/assignees", map[string]any{"assignees": []string{assignee}}, nil); err != nil {
			return fmt.Errorf("assign %s: %w", assignee, err)
		}
	}
	return nil
}

// Escalate hands a pull request to a person: it adds the label, assigns
// them, takes the draft the agent opened out of draft, and then says why in
// a comment. Adding a label or an assignee twice changes nothing, and nor
// does readying a pull request that is ready, but a comment posted twice is
// posted twice. So the comment comes last, only once the label and the
// assignee are on, and a retry after a failure can't post it again. A draft
// that can't be readied doesn't hold the handoff back: the comment says so.
// With keepDraft, a draft stays one: a pull request that holds a change no
// CodeRabbit review covers is its owner's to make ready.
func Escalate(ctx context.Context, api Writer, owner, repo string, number int, label, assignee, why string, keepDraft bool) error {
	base := fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number)
	if err := labelAndAssign(ctx, api, base, label, assignee); err != nil {
		return err
	}
	if !keepDraft {
		if err := readyFirstDraft(ctx, api, owner, repo, number); err != nil {
			why += "\n" + notReadied + "\n"
		}
	}
	if err := api.Do(ctx, "POST", base+"/comments", map[string]any{"body": why}, nil); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	return nil
}

// EscalateDraft hands off a pull request after a round pushed review-held
// changes: it labels and assigns the pull request, converts it back to a draft
// if it was already ready for review (failing before posting the comment if
// drafts are unsupported or conversion fails, so review-held changes never
// finish handoff as a ready pull request), and then posts why.
func EscalateDraft(ctx context.Context, api Writer, owner, repo string, number int, label, assignee, why string) error {
	base := fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number)
	if err := labelAndAssign(ctx, api, base, label, assignee); err != nil {
		return err
	}
	if err := EnsureDraft(ctx, api, owner, repo, number); err != nil {
		return err
	}
	if err := api.Do(ctx, "POST", base+"/comments", map[string]any{"body": why}, nil); err != nil {
		return fmt.Errorf("comment: %w", err)
	}
	return nil
}

// Unlabel takes a label off a pull request. A label that isn't there is
// not an error.
func Unlabel(ctx context.Context, api API, owner, repo string, number int, label string) error {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/labels/%s", owner, repo, number, url.PathEscape(label))
	err := api.Do(ctx, "DELETE", path, nil, nil)
	var gh *githubapp.Error
	if errors.As(err, &gh) && gh.Status == 404 {
		return nil
	}
	return err
}
