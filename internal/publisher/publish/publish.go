// Package publish moves a verified change onto GitHub in its owner's name,
// marked as the agent's work. It never touches the agent's checkout: it
// fetches the parent commit into a fresh directory, applies the patch, checks
// protected paths and credentials again, and pushes one commit. A push never
// overwrites anything: a new branch must not exist yet, and a fix round lands
// only while the branch still points at the commit the agent worked from.
package publish

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// API is the GitHub calls the publisher makes, so tests can replace them.
type API = githubapp.API

// Writer is what changing a pull request needs: REST, and GraphQL for what
// only GraphQL offers, such as reading whether it is a draft.
type Writer interface {
	API
	GraphQL
}

// Account is a GitHub account a commit names: the owner, or the App's bot
// user.
type Account = githubapp.Account

// BotFor finds the bot account of the App the client's login came
// through. A user's token lists only that App's installations, so the
// first names it.
func BotFor(ctx context.Context, api API) (Account, error) {
	return githubapp.BotFor(ctx, api)
}

// BranchPrefix starts every branch the framework pushes.
const BranchPrefix = "agy/"

var (
	branchPattern  = regexp.MustCompile(`^agy/[A-Za-z0-9][A-Za-z0-9._-]{0,80}$`)
	adoptedPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,200}$`)
	shaPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	unsafeRef      = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	dots           = regexp.MustCompile(`\.{2,}`)
)

// BranchFor returns the work branch for a ticket key, such as agy/KW-12. It
// keeps the key's case: Jira links branches to tickets by the uppercase key.
func BranchFor(key string) string {
	slug := dots.ReplaceAllString(unsafeRef.ReplaceAllString(key, "-"), "-")
	slug = strings.Trim(strings.TrimSuffix(slug, ".lock"), "-.")
	if len(slug) > 80 {
		slug = strings.Trim(slug[:80], "-.")
	}
	return BranchPrefix + slug
}

// ValidBranchName reports whether b is a safe git branch name that is never
// main, master, or HEAD.
func ValidBranchName(b string) bool {
	badShape := !adoptedPattern.MatchString(b) || strings.Contains(b, "..") || strings.Contains(b, "//") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".")
	if badShape || strings.EqualFold(b, "main") || strings.EqualFold(b, "master") || strings.EqualFold(b, "HEAD") {
		return false
	}
	for _, part := range strings.Split(b, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func validBranch(b string) bool {
	return branchPattern.MatchString(b) && !strings.Contains(b, "..") && !strings.HasSuffix(b, ".lock") && !strings.HasSuffix(b, ".")
}

func validChangeBranch(ch Change) bool {
	if ch.AdoptedBranch && !ch.NewBranch {
		return ValidBranchName(ch.Branch)
	}
	return validBranch(ch.Branch)
}

// Change is one verified patch and where it lands.
type Change struct {
	Owner, Repo string
	Remote      string // defaults to https://github.com/<Owner>/<Repo>.git; tests use a local path
	Parent      string // the full SHA the patch was made against
	// MergeParent, when non-empty, makes the pushed commit a 2-parent merge
	// commit with parents [Parent, MergeParent], verified against the 3-way
	// merge of both parents.
	MergeParent string
	Branch      string
	// NewBranch creates Branch, which must not exist yet. Otherwise Branch
	// must still point at Parent, and the new commit fast-forwards it.
	NewBranch bool
	// AdoptedBranch says Branch is the existing branch of a pull request the
	// owner adopted, which need not start with BranchPrefix.
	AdoptedBranch bool
	Message       string
	Patch         []byte
	// Protected returns which of the given paths are protected.
	Protected func(paths []string) []string
	// Held, when non-nil, returns which of the given paths are review-held
	// (permitted to change, but reported in Pushed.Held so the pull request is
	// held as a draft with needs-human until its owner reviews it).
	Held func(paths []string) []string
	// BeforePush, when non-nil, runs after the commit is built and verified
	// locally and before git push updates the remote branch.
	BeforePush func(held []string) error
}

// ErrBranchMoved is a fix round's push refused because the branch is no
// longer where the fix was made: someone pushed to it, updated it or
// deleted it while the round ran. Nothing landed, and the fix is for a head
// the branch doesn't have, so the round is for planning again.
var ErrBranchMoved = errors.New("the branch moved")

// ErrPushRejected is a fix round's push refused while the remote branch tip is
// confirmed still at Parent (for example, rejected by a repository rule).
var ErrPushRejected = errors.New("the remote rejected the push")

// Pushed is the commit that landed.
type Pushed struct {
	SHA   string   `json:"sha"`
	Files []string `json:"files"`
	// Held lists sorted review-held paths changed by the agent in this commit
	// (excluding clean upstream MergeParent changes on a 2-parent merge).
	Held []string `json:"held,omitempty"`
	// CleanMerge reports that a 2-parent merge commit had zero 3-way merge
	// conflicts and its committed tree equals the clean 3-way merge of
	// Parent and MergeParent with no extra edits.
	CleanMerge bool `json:"clean_merge,omitempty"`
	// Adopted means the branch already held this exact change, pushed by an
	// earlier attempt that stopped before it could record the push.
	Adopted bool `json:"adopted,omitempty"`
}

// Push applies the change to a fresh clone of its parent commit and pushes it
// as one commit, naming author and committer. dir must be an empty scratch
// directory. token acts as the owner, who must be able to push to Owner/Repo.
func Push(ctx context.Context, token string, author, committer Account, ch Change, dir string) (Pushed, error) {
	isMerge := ch.MergeParent != ""
	switch {
	case !validChangeBranch(ch):
		return Pushed{}, fmt.Errorf("branch %q is not an %s work branch", ch.Branch, BranchPrefix)
	case !shaPattern.MatchString(ch.Parent):
		return Pushed{}, fmt.Errorf("parent %q is not a full commit SHA", ch.Parent)
	case isMerge && ch.NewBranch:
		return Pushed{}, errors.New("a merge commit cannot create a new branch")
	case isMerge && !shaPattern.MatchString(ch.MergeParent):
		return Pushed{}, fmt.Errorf("merge parent %q is not a full commit SHA", ch.MergeParent)
	case isMerge && ch.MergeParent == ch.Parent:
		return Pushed{}, errors.New("merge parent must differ from parent")
	case !isMerge && len(ch.Patch) == 0:
		return Pushed{}, errors.New("empty patch")
	case ch.Protected == nil:
		return Pushed{}, errors.New("no protected-path check")
	}
	g := gitRunner{dir: dir, token: token}
	remote := ch.Remote
	if remote == "" {
		remote = fmt.Sprintf("https://github.com/%s/%s.git", ch.Owner, ch.Repo)
	}
	names := []string{
		"GIT_AUTHOR_NAME=" + author.Login, "GIT_AUTHOR_EMAIL=" + author.Email(),
		"GIT_COMMITTER_NAME=" + committer.Login, "GIT_COMMITTER_EMAIL=" + committer.Email(),
	}
	var files, held []string
	var cleanMerge bool
	var err error
	if isMerge {
		files, held, cleanMerge, err = g.buildMergeCommit(ctx, remote, names, ch)
	} else {
		files, held, err = g.buildSingleParentCommit(ctx, remote, names, ch)
	}
	if err != nil {
		return Pushed{}, err
	}
	if ch.BeforePush != nil {
		tip, terr := g.remoteTip(ctx, ch.Branch)
		switch {
		case terr != nil:
			return Pushed{}, fmt.Errorf("check %s before push: %w", ch.Branch, terr)
		case tip != "" && g.adoptable(ctx, tip):
			if err := ch.BeforePush(held); err != nil {
				return Pushed{}, err
			}
			return Pushed{SHA: tip, Files: files, Held: held, CleanMerge: cleanMerge, Adopted: true}, nil
		case ch.NewBranch && tip != "":
			return Pushed{}, fmt.Errorf("push %s: the branch already exists, at %s", ch.Branch, short(tip))
		case !ch.NewBranch && tip == "":
			return Pushed{}, fmt.Errorf("%w: %s is gone, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(ch.Parent))
		case !ch.NewBranch && tip != ch.Parent:
			return Pushed{}, fmt.Errorf("%w: %s is at %s, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(tip), short(ch.Parent))
		}
		if err := ch.BeforePush(held); err != nil {
			return Pushed{}, err
		}
	}
	sha, err := g.run(ctx, nil, "rev-parse", "HEAD")
	if err != nil {
		return Pushed{}, err
	}
	// The lease makes the push conditional on the branch's current state on
	// GitHub: absent for a new branch, or still at Parent for a fix round.
	// Either way nothing anyone else pushed can be overwritten.
	lease := "--force-with-lease=refs/heads/" + ch.Branch + ":"
	if !ch.NewBranch {
		lease += ch.Parent
	}
	if _, err := g.run(ctx, nil, "push", "--quiet", lease, "origin", "HEAD:refs/heads/"+ch.Branch); err != nil {
		// Where the branch is now says why: an earlier attempt's push of
		// this very commit, a branch someone else moved, or neither, as when
		// the network or a rule refused it.
		tip, terr := g.remoteTip(ctx, ch.Branch)
		switch {
		case terr != nil:
			return Pushed{}, fmt.Errorf("push %s: %w", ch.Branch, err)
		case tip != "" && g.adoptable(ctx, tip):
			return Pushed{SHA: tip, Files: files, Held: held, CleanMerge: cleanMerge, Adopted: true}, nil
		case ch.NewBranch && tip != "":
			return Pushed{}, fmt.Errorf("push %s (the branch already exists, at %s): %w", ch.Branch, short(tip), err)
		case !ch.NewBranch && tip == "":
			return Pushed{}, fmt.Errorf("%w: %s is gone, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(ch.Parent))
		case !ch.NewBranch && tip != ch.Parent:
			return Pushed{}, fmt.Errorf("%w: %s is at %s, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(tip), short(ch.Parent))
		case !ch.NewBranch && tip == ch.Parent:
			return Pushed{}, fmt.Errorf("push %s (%w): %w", ch.Branch, ErrPushRejected, err)
		}
		return Pushed{}, fmt.Errorf("push %s: %w", ch.Branch, err)
	}
	return Pushed{SHA: strings.TrimSpace(string(sha)), Files: files, Held: held, CleanMerge: cleanMerge}, nil
}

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
	if err := api.Do(ctx, "POST", base+"/labels", map[string]any{"labels": []string{label}}, nil); err != nil {
		return fmt.Errorf("add label %s: %w", label, err)
	}
	if assignee != "" {
		if err := api.Do(ctx, "POST", base+"/assignees", map[string]any{"assignees": []string{assignee}}, nil); err != nil {
			return fmt.Errorf("assign %s: %w", assignee, err)
		}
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
	if err := api.Do(ctx, "POST", base+"/labels", map[string]any{"labels": []string{label}}, nil); err != nil {
		return fmt.Errorf("add label %s: %w", label, err)
	}
	if assignee != "" {
		if err := api.Do(ctx, "POST", base+"/assignees", map[string]any{"assignees": []string{assignee}}, nil); err != nil {
			return fmt.Errorf("assign %s: %w", assignee, err)
		}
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

// gitRunner runs git in the publisher's own clone. The token reaches git
// only through its environment, never through arguments or a config file, so
// it does not show in the process list or land on disk.
type gitRunner struct {
	dir   string
	token string
}

func (g gitRunner) run(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	full := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = g.dir
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
	env := proc.CleanEnv("GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader",
		"GIT_CONFIG_VALUE_0=AUTHORIZATION: basic "+basic)
	cmd.Env = append(env, extraEnv...)
	proc.Group(cmd, 5*time.Second)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.NewReplacer(g.token, "<token>", basic, "<token>").Replace(stderr.String())
		if said := strings.TrimSpace(msg); said != "" {
			return nil, fmt.Errorf("git %s: %s: %w", args[0], said, err)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// remoteTip is the commit the branch is at on the remote, or "" where the
// remote has no such branch.
func (g gitRunner) remoteTip(ctx context.Context, branch string) (string, error) {
	out, err := g.run(ctx, nil, "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	wantRef := "refs/heads/" + branch
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		tip, ref, ok := strings.Cut(line, "\t")
		if !ok || ref != wantRef {
			continue
		}
		if !shaPattern.MatchString(tip) {
			return "", fmt.Errorf("the remote names %s's tip %q, which isn't a commit SHA", branch, tip)
		}
		return tip, nil
	}
	return "", nil
}

// adoptable reports whether tip, the branch's commit on the remote, is this
// very change: the same tree, parent, author and message as the commit just
// made, from an earlier attempt that stopped before it could record the push.
func (g gitRunner) adoptable(ctx context.Context, tip string) bool {
	if _, err := g.run(ctx, nil, "fetch", "--quiet", "--depth", "1", "origin", tip); err != nil {
		return false
	}
	theirs, err1 := g.identity(ctx, tip)
	ours, err2 := g.identity(ctx, "HEAD")
	return err1 == nil && err2 == nil && theirs == ours
}

// identity is a commit without its timestamps: tree, parents, author and
// committer emails, and message. It reads the raw object, because a shallow
// clone hides the parents of its boundary commits from git log.
func (g gitRunner) identity(ctx context.Context, rev string) (string, error) {
	raw, err := g.run(ctx, nil, "cat-file", "commit", rev)
	if err != nil {
		return "", err
	}
	header, message, _ := strings.Cut(string(raw), "\n\n")
	var keep []string
	for _, line := range strings.Split(header, "\n") {
		field, value, _ := strings.Cut(line, " ")
		switch field {
		case "tree", "parent":
			keep = append(keep, line)
		case "author", "committer":
			// "Name <email> 1760000000 -0600": drop the time.
			if i := strings.LastIndex(value, ">"); i >= 0 {
				keep = append(keep, field+" "+value[:i+1])
			}
		}
	}
	return strings.Join(keep, "\n") + "\n\n" + message, nil
}

type stagedFile struct {
	status  byte // A, M, D or T
	oldMode string
	mode    string // 120000 is a symlink, 160000 a submodule
	newID   string
	path    string
}

func (g gitRunner) buildSingleParentCommit(ctx context.Context, remote string, names []string, ch Change) ([]string, []string, error) {
	steps := [][]string{
		{"init", "--quiet", "--initial-branch", "agy-publish"},
		{"remote", "add", "origin", remote},
		{"fetch", "--quiet", "--depth", "1", "origin", ch.Parent},
		{"checkout", "--quiet", "--detach", "FETCH_HEAD"},
	}
	for _, args := range steps {
		if _, err := g.run(ctx, nil, args...); err != nil {
			return nil, nil, err
		}
	}
	patchFile := filepath.Join(g.dir, ".git", "agy-change.patch")
	if err := os.WriteFile(patchFile, ch.Patch, layout.FileMode); err != nil {
		return nil, nil, err
	}
	if _, err := g.run(ctx, nil, "apply", "--index", "--whitespace=nowarn", patchFile); err != nil {
		return nil, nil, fmt.Errorf("apply the patch to %s: %w", short(ch.Parent), err)
	}
	staged, err := g.staged(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(staged) == 0 {
		return nil, nil, errors.New("the patch changes nothing")
	}
	files := make([]string, 0, len(staged))
	var links []string
	for _, f := range staged {
		files = append(files, f.path)
		if f.mode == "120000" || f.mode == "160000" || f.oldMode == "160000" {
			links = append(links, f.path)
		}
	}
	if len(links) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish symlinks or submodules: %s", scrubJoinedPaths(links))
	}
	symLinks, err := g.treeSymlinks(ctx, "HEAD")
	if err != nil {
		return nil, nil, err
	}
	idxLinks, err := g.indexSymlinks(ctx)
	if err != nil {
		return nil, nil, err
	}
	symLinks = mergeSymlinkMappings(symLinks, idxLinks)
	hits, err := matchProtectedAliases(files, symLinks, ch.Protected)
	if err != nil {
		return nil, nil, err
	}
	if len(hits) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish changes to protected paths: %s", scrubJoinedPaths(hits))
	}
	var held []string
	if ch.Held != nil {
		held = matchHeldAliases(files, symLinks, ch.Protected, ch.Held)
	}
	found, err := g.secrets(ctx, staged, "")
	if err != nil {
		return nil, nil, err
	}
	if len(found) > 0 {
		return nil, nil, fmt.Errorf("refusing to publish what looks like a credential: %s", strings.Join(found, "; "))
	}
	if _, err := g.run(ctx, names, "commit", "--quiet", "--no-verify", "-m", ch.Message); err != nil {
		return nil, nil, err
	}
	return files, held, nil
}

func (g gitRunner) buildMergeCommit(ctx context.Context, remote string, names []string, ch Change) ([]string, []string, bool, error) {
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch", "agy-publish"},
		{"remote", "add", "origin", remote},
	} {
		if _, err := g.run(ctx, nil, args...); err != nil {
			return nil, nil, false, err
		}
	}
	if err := g.fetchMergeParents(ctx, ch.Parent, ch.MergeParent); err != nil {
		return nil, nil, false, err
	}
	symLinks, err := g.treeSymlinks(ctx, ch.Parent, ch.MergeParent)
	if err != nil {
		return nil, nil, false, err
	}
	expectedProtected, expectedHeld, cleanMergeTree, symLinks, err := g.expectedProtectedMerge(ctx, ch.Parent, ch.MergeParent, symLinks, ch.Protected, ch.Held)
	if err != nil {
		return nil, nil, false, err
	}
	if len(ch.Patch) > 0 {
		patchFile := filepath.Join(g.dir, ".git", "agy-change.patch")
		if err := os.WriteFile(patchFile, ch.Patch, layout.FileMode); err != nil {
			return nil, nil, false, err
		}
		if _, err := g.run(ctx, nil, "apply", "--index", "--whitespace=nowarn", patchFile); err != nil {
			return nil, nil, false, fmt.Errorf("apply the patch to %s: %w", short(ch.Parent), err)
		}
	}
	idxLinks, err := g.indexSymlinks(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	symLinks = mergeSymlinkMappings(symLinks, idxLinks)
	realProtected := realProtectedMatcher(symLinks, ch.Protected)
	realHeld := realHeldMatcher(symLinks, ch.Protected, ch.Held)
	staged, err := g.staged(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	files := make([]string, 0, len(staged))
	for _, f := range staged {
		files = append(files, f.path)
	}
	links, err := g.disallowedMergeLinks(ctx, staged, ch.Parent, ch.MergeParent)
	if err != nil {
		return nil, nil, false, err
	}
	if len(links) > 0 {
		return nil, nil, false, fmt.Errorf("refusing to publish symlinks or submodules: %s", scrubJoinedPaths(links))
	}
	rawHits, err := g.verifyProtectedIndex(ctx, files, expectedProtected, realProtected)
	if err != nil {
		return nil, nil, false, err
	}
	hits, err := matchProtectedAliases(rawHits, symLinks, ch.Protected)
	if err != nil {
		return nil, nil, false, err
	}
	if len(hits) > 0 {
		return nil, nil, false, fmt.Errorf("refusing to publish changes to protected paths: %s", scrubJoinedPaths(hits))
	}
	var held []string
	if ch.Held != nil {
		rawHeld, herr := g.verifyProtectedIndex(ctx, files, expectedHeld, realHeld)
		if herr != nil {
			return nil, nil, false, herr
		}
		held = matchHeldAliases(rawHeld, symLinks, ch.Protected, ch.Held)
	}
	found, err := g.secrets(ctx, staged, ch.MergeParent)
	if err != nil {
		return nil, nil, false, err
	}
	if len(found) > 0 {
		return nil, nil, false, fmt.Errorf("refusing to publish what looks like a credential: %s", strings.Join(found, "; "))
	}
	treeOut, err := g.run(ctx, nil, "write-tree")
	if err != nil {
		return nil, nil, false, err
	}
	finalTree := strings.TrimSpace(string(treeOut))
	commitOut, err := g.run(ctx, names, "commit-tree", finalTree, "-p", ch.Parent, "-p", ch.MergeParent, "-m", ch.Message)
	if err != nil {
		return nil, nil, false, err
	}
	if _, err := g.run(ctx, nil, "update-ref", "HEAD", strings.TrimSpace(string(commitOut))); err != nil {
		return nil, nil, false, err
	}
	return files, held, cleanMergeTree != "" && finalTree == cleanMergeTree, nil
}

func (g gitRunner) fetchMergeParents(ctx context.Context, parent, mergeParent string) error {
	if _, err := g.run(ctx, nil, "fetch", "--quiet", "--depth", "64", "origin", parent, mergeParent); err != nil {
		return err
	}
	for _, flag := range []string{"--deepen=256", "--deepen=1024", "--unshallow"} {
		if g.hasCompleteMergeBase(ctx, parent, mergeParent) {
			return nil
		}
		if flag == "--unshallow" {
			shallowOut, serr := g.run(ctx, nil, "rev-parse", "--is-shallow-repository")
			if serr != nil || strings.TrimSpace(string(shallowOut)) != "true" {
				break
			}
		}
		if _, err := g.run(ctx, nil, "fetch", "--quiet", flag, "origin", parent, mergeParent); err != nil {
			return err
		}
	}
	if _, err := g.run(ctx, nil, "merge-base", parent, mergeParent); err != nil {
		return fmt.Errorf("merge-base %s %s: %w", short(parent), short(mergeParent), err)
	}
	if !g.hasCompleteMergeBase(ctx, parent, mergeParent) {
		return fmt.Errorf("merge-base %s %s: history incomplete after fetch", short(parent), short(mergeParent))
	}
	return nil
}

func (g gitRunner) hasCompleteMergeBase(ctx context.Context, parent, mergeParent string) bool {
	out, err := g.run(ctx, nil, "merge-base", "--all", parent, mergeParent)
	if err != nil {
		return false
	}
	bases := strings.Fields(string(out))
	if len(bases) == 0 {
		return false
	}
	shallowRaw, err := os.ReadFile(filepath.Join(g.dir, ".git", "shallow"))
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || len(bases) > 1 {
		return false
	}
	shallow := map[string]bool{}
	for _, s := range strings.Fields(string(shallowRaw)) {
		shallow[s] = true
	}
	if len(shallow) == 0 {
		return true
	}
	revs, err := g.run(ctx, nil, "rev-list", parent, mergeParent, "^"+bases[0])
	if err != nil {
		return false
	}
	for _, oid := range strings.Fields(string(revs)) {
		if shallow[oid] {
			return false
		}
	}
	return true
}

func (g gitRunner) expectedProtectedMerge(ctx context.Context, parent, mergeParent string, symLinks []symlinkMapping, rawProtectedFn, rawHeldFn func([]string) []string) (map[string]string, map[string]string, string, []symlinkMapping, error) {
	if _, err := g.run(ctx, nil, "checkout", "--quiet", "--force", "--detach", parent); err != nil {
		return nil, nil, "", nil, err
	}
	mergeIdent := []string{
		"GIT_AUTHOR_NAME=agy", "GIT_AUTHOR_EMAIL=agy@localhost",
		"GIT_COMMITTER_NAME=agy", "GIT_COMMITTER_EMAIL=agy@localhost",
	}
	_, mergeErr := g.run(ctx, mergeIdent, "merge", "--no-commit", "--no-ff", mergeParent)
	unmerged, err := g.unmergedEntries(ctx)
	if err != nil {
		return nil, nil, "", nil, err
	}
	if mergeErr != nil && len(unmerged) == 0 {
		return nil, nil, "", nil, mergeErr
	}
	idxLinks, err := g.indexSymlinks(ctx)
	if err != nil {
		return nil, nil, "", nil, err
	}
	symLinks = mergeSymlinkMappings(symLinks, idxLinks)
	protectedFn := realProtectedMatcher(symLinks, rawProtectedFn)
	heldFn := realHeldMatcher(symLinks, rawProtectedFn, rawHeldFn)
	mergedStage0, err := g.indexStage0(ctx)
	if err != nil {
		return nil, nil, "", nil, err
	}
	parentTree, err := g.treeEntries(ctx, parent)
	if err != nil {
		return nil, nil, "", nil, err
	}
	mergeTree, err := g.treeEntries(ctx, mergeParent)
	if err != nil {
		return nil, nil, "", nil, err
	}
	heldConflicts := map[string]bool{}
	if len(unmerged) > 0 {
		hitSet := map[string]bool{}
		var hits []string
		addHits := func(ps []string) {
			for _, p := range ps {
				if p != "" && !hitSet[p] {
					hitSet[p] = true
					hits = append(hits, p)
				}
			}
		}
		for _, u := range unmerged {
			aside := movedAsidePaths(u, mergedStage0, parentTree, mergeTree)
			origHits := protectedFn(aside)
			addHits(origHits)
			if len(origHits) == 0 {
				addHits(protectedFn([]string{u.path}))
			}
			if heldFn != nil {
				origHeld := heldFn(aside)
				for _, p := range origHeld {
					heldConflicts[p] = true
				}
				if len(origHeld) == 0 {
					for _, p := range heldFn([]string{u.path}) {
						heldConflicts[p] = true
					}
				}
			}
		}
		if len(hits) > 0 {
			reported, rerr := matchProtectedAliases(hits, symLinks, rawProtectedFn)
			if rerr != nil {
				return nil, nil, "", nil, rerr
			}
			return nil, nil, "", nil, fmt.Errorf("refusing to publish merge conflict on protected paths: %s", scrubJoinedPaths(reported))
		}
	}
	cleanMergeTree := ""
	if mergeErr == nil && len(unmerged) == 0 {
		treeOut, err := g.run(ctx, nil, "write-tree")
		if err != nil {
			return nil, nil, "", nil, err
		}
		cleanMergeTree = strings.TrimSpace(string(treeOut))
	}
	candidates := unionTreePaths(mergedStage0, parentTree, mergeTree)
	expected := map[string]string{}
	for _, p := range protectedFn(candidates) {
		expected[p] = mergedStage0[p]
	}
	var expectedHeld map[string]string
	if heldFn != nil {
		expectedHeld = map[string]string{}
		for _, p := range heldFn(candidates) {
			expectedHeld[p] = mergedStage0[p]
		}
		for p := range heldConflicts {
			expectedHeld[p] = "conflict"
		}
	}
	if _, err := g.run(ctx, nil, "reset", "--quiet", "--hard", parent); err != nil {
		return nil, nil, "", nil, err
	}
	if _, err := g.run(ctx, nil, "clean", "-fdq"); err != nil {
		return nil, nil, "", nil, err
	}
	_ = os.Remove(filepath.Join(g.dir, ".git", "MERGE_HEAD"))
	return expected, expectedHeld, cleanMergeTree, symLinks, nil
}

type unmergedEntry struct {
	path   string
	stage2 string
	stage3 string
}

func (g gitRunner) unmergedEntries(ctx context.Context) ([]unmergedEntry, error) {
	out, err := g.run(ctx, nil, "ls-files", "-u", "-z")
	if err != nil {
		return nil, err
	}
	idx := map[string]int{}
	var entries []unmergedEntry
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		pos, seen := idx[p]
		if !seen {
			pos = len(entries)
			idx[p] = pos
			entries = append(entries, unmergedEntry{path: p})
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			continue
		}
		switch fields[2] {
		case "2":
			entries[pos].stage2 = fields[0] + ":" + fields[1]
		case "3":
			entries[pos].stage3 = fields[0] + ":" + fields[1]
		}
	}
	return entries, nil
}

func (g gitRunner) indexStage0(ctx context.Context) (map[string]string, error) {
	out, err := g.run(ctx, nil, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 && fields[2] == "0" {
			entries[p] = fields[0] + ":" + fields[1]
		}
	}
	return entries, nil
}

func (g gitRunner) treeEntries(ctx context.Context, rev string) (map[string]string, error) {
	raw, err := g.run(ctx, nil, "ls-tree", "-r", "-z", rev)
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, entry := range strings.Split(string(raw), "\x00") {
		meta, p, ok := strings.Cut(entry, "\t")
		if !ok || p == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 {
			entries[p] = fields[0] + ":" + fields[2]
		}
	}
	return entries, nil
}

func movedAsidePaths(u unmergedEntry, stage0, parentTree, mergeTree map[string]string) []string {
	var out []string
	uKnown := parentTree[u.path] != "" || mergeTree[u.path] != ""
	for i := 1; i < len(u.path); i++ {
		if u.path[i] != '~' {
			continue
		}
		orig := u.path[:i]
		pEntry, mEntry := parentTree[orig], mergeTree[orig]
		if (pEntry == "" && mEntry == "") || stage0[orig] != "" {
			continue
		}
		matchesOrig := (u.stage2 != "" && u.stage2 == pEntry) || (u.stage3 != "" && u.stage3 == mEntry)
		if !uKnown || matchesOrig {
			out = append(out, orig)
		}
	}
	return out
}

func unionTreePaths(stage0, parentTree, mergeTree map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range []map[string]string{stage0, parentTree, mergeTree} {
		for p := range m {
			if p != "" && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

func (g gitRunner) verifyProtectedIndex(ctx context.Context, stagedPaths []string, expected map[string]string, protectedFn func([]string) []string) ([]string, error) {
	stage0, err := g.indexStage0(ctx)
	if err != nil {
		return nil, err
	}
	checkSet := map[string]bool{}
	for p := range expected {
		checkSet[p] = true
	}
	for _, p := range protectedFn(stagedPaths) {
		checkSet[p] = true
	}
	var hits []string
	for p := range checkSet {
		if stage0[p] != expected[p] {
			hits = append(hits, p)
		}
	}
	sort.Strings(hits)
	return hits, nil
}

func (g gitRunner) disallowedMergeLinks(ctx context.Context, staged []stagedFile, parent, mergeParent string) ([]string, error) {
	var links []string
	for _, f := range staged {
		if f.mode != "120000" && f.mode != "160000" && f.oldMode != "160000" {
			continue
		}
		pMode, _, pOID, err := g.entryAt(ctx, parent, f.path)
		if err != nil {
			return nil, err
		}
		mMode, _, mOID, err := g.entryAt(ctx, mergeParent, f.path)
		if err != nil {
			return nil, err
		}
		if f.status == 'D' && f.oldMode == "160000" && mMode == "" {
			continue
		}
		if f.mode == "120000" {
			got := f.mode + ":" + f.newID
			if got == pMode+":"+pOID || got == mMode+":"+mOID {
				continue
			}
		}
		links = append(links, f.path)
	}
	return links, nil
}

func (g gitRunner) entryAt(ctx context.Context, rev, p string) (mode, kind, oid string, err error) {
	out, err := g.run(ctx, nil, "--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", rev, "--", p)
	if err != nil {
		return "", "", "", err
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || name != p {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) == 3 {
			return fields[0], fields[1], fields[2], nil
		}
	}
	return "", "", "", nil
}

func (g gitRunner) blobAt(ctx context.Context, rev, p string) ([]byte, error) {
	mode, kind, oid, err := g.entryAt(ctx, rev, p)
	if err != nil || kind != "blob" || mode == "120000" {
		return nil, err
	}
	return g.run(ctx, nil, "cat-file", "blob", oid)
}

// staged lists the staged changes against HEAD, with their file modes.
func (g gitRunner) staged(ctx context.Context) ([]stagedFile, error) {
	out, err := g.run(ctx, nil, "diff", "--cached", "--no-ext-diff", "--raw", "--no-abbrev", "-z", "--no-renames", "HEAD")
	if err != nil {
		return nil, err
	}
	// Each entry is ":<old mode> <new mode> <old id> <new id> <status>" then
	// the path, each ending in a NUL.
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var files []stagedFile
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || meta[4] == "" {
			return nil, fmt.Errorf("unexpected diff entry %q", fields[i])
		}
		files = append(files, stagedFile{
			status:  meta[4][0],
			oldMode: meta[0],
			mode:    meta[1],
			newID:   meta[3],
			path:    fields[i+1],
		})
	}
	return files, nil
}

// secrets scans each added or changed file, as staged, against its version
// in the parent commit (and mergeParent when non-empty), plus any blob moved
// or split from another staged path in those commits, and says which files
// gained a credential.
func (g gitRunner) secrets(ctx context.Context, files []stagedFile, mergeParent string) ([]string, error) {
	var prior secretscan.Baseline
	loadedPrior := false
	var found []string
	for _, f := range files {
		if f.status == 'D' || f.mode == "160000" {
			continue
		}
		after, err := g.run(ctx, nil, "cat-file", "blob", ":0:"+f.path)
		if err != nil {
			return nil, err
		}
		before, err := g.blobAt(ctx, "HEAD", f.path)
		if err != nil {
			return nil, err
		}
		befores := [][]byte{before}
		if mergeParent != "" {
			mergeBefore, merr := g.blobAt(ctx, mergeParent, f.path)
			if merr != nil {
				return nil, merr
			}
			befores = append(befores, mergeBefore)
		}
		if len(secretscan.AddedAll(after, befores...)) == 0 {
			continue
		}
		if !loadedPrior {
			for _, df := range files {
				if df.oldMode == "160000" {
					continue
				}
				b, berr := g.blobAt(ctx, "HEAD", df.path)
				if berr != nil {
					return nil, berr
				}
				prior.Add(b)
				if mergeParent != "" {
					mb, merr := g.blobAt(ctx, mergeParent, df.path)
					if merr != nil {
						return nil, merr
					}
					prior.Add(mb)
				}
			}
			loadedPrior = true
		}
		if rules := prior.Added(after, befores...); len(rules) > 0 {
			found = append(found, f.path+" ("+strings.Join(rules, ", ")+")")
		}
	}
	return found, nil
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

const (
	maxExpandedAliases = 256
	maxAliasDepth      = 8
)

type symlinkMapping struct {
	link   string
	target string
}

type aliasItem struct {
	path string
	used []int
}

func matchPathPrefixFold(q, target string) (suffix string, exact, matched bool) {
	rem, tRem := q, target
	for {
		tSeg, tRest, tMore := strings.Cut(tRem, "/")
		qSeg, qRest, qMore := strings.Cut(rem, "/")
		if !strings.EqualFold(qSeg, tSeg) {
			return "", false, false
		}
		if !tMore {
			if !qMore {
				return "", true, true
			}
			return "/" + qRest, false, true
		}
		if !qMore {
			return "", false, false
		}
		tRem, rem = tRest, qRest
	}
}

func mergeSymlinkMappings(a, b []symlinkMapping) []symlinkMapping {
	if len(b) == 0 {
		return a
	}
	seen := make(map[symlinkMapping]bool, len(a)+len(b))
	out := make([]symlinkMapping, 0, len(a)+len(b))
	for _, list := range [][]symlinkMapping{a, b} {
		for _, m := range list {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out
}

func (g gitRunner) treeSymlinks(ctx context.Context, revs ...string) ([]symlinkMapping, error) {
	seen := map[symlinkMapping]bool{}
	var out []symlinkMapping
	for _, rev := range revs {
		if rev == "" {
			continue
		}
		lsOut, err := g.run(ctx, nil, "ls-tree", "-r", "-z", "--full-tree", rev)
		if err != nil {
			return nil, err
		}
		rawLinks := map[string]string{}
		for _, entry := range strings.Split(string(lsOut), "\x00") {
			meta, name, ok := strings.Cut(entry, "\t")
			if !ok || name == "" {
				continue
			}
			fields := strings.Fields(meta)
			if len(fields) != 3 || fields[0] != "120000" || fields[1] != "blob" {
				continue
			}
			targetRaw, err := g.run(ctx, nil, "cat-file", "blob", fields[2])
			if err != nil {
				return nil, err
			}
			rawLinks[name] = string(targetRaw)
		}
		for _, m := range resolveRepoSymlinks(rawLinks) {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	return out, nil
}

func (g gitRunner) indexSymlinks(ctx context.Context) ([]symlinkMapping, error) {
	lsOut, err := g.run(ctx, nil, "ls-files", "-s", "-z")
	if err != nil {
		return nil, err
	}
	rawLinks := map[string]string{}
	for _, entry := range strings.Split(string(lsOut), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		if !ok || name == "" {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[0] != "120000" || fields[2] != "0" {
			continue
		}
		targetRaw, err := g.run(ctx, nil, "cat-file", "blob", fields[1])
		if err != nil {
			return nil, err
		}
		rawLinks[name] = string(targetRaw)
	}
	return resolveRepoSymlinks(rawLinks), nil
}

func resolveRepoSymlinks(rawLinks map[string]string) []symlinkMapping {
	if len(rawLinks) == 0 {
		return nil
	}
	keys := make([]string, 0, len(rawLinks))
	for k := range rawLinks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []symlinkMapping
	for _, link := range keys {
		seenTarget := ""
		if target, ok := evalRepoPath(link, keys, rawLinks, false, 0); ok && target != "" && target != link {
			seenTarget = target
			out = append(out, symlinkMapping{link: link, target: target})
		}
		if target, ok := evalRepoPath(link, keys, rawLinks, true, 0); ok && target != "" && target != link && target != seenTarget {
			out = append(out, symlinkMapping{link: link, target: target})
		}
	}
	return out
}

func isGitSeg(seg string) bool {
	trimmed := strings.TrimRight(strings.ToLower(seg), ". ")
	return trimmed == ".git"
}

func lookupRepoLink(prefix string, sortedKeys []string, rawLinks map[string]string, foldCase bool) (string, bool) {
	if target, ok := rawLinks[prefix]; ok {
		return target, true
	}
	if !foldCase {
		return "", false
	}
	for _, k := range sortedKeys {
		if strings.EqualFold(k, prefix) {
			return rawLinks[k], true
		}
	}
	return "", false
}

func evalRepoPath(p string, sortedKeys []string, rawLinks map[string]string, foldCase bool, hops int) (string, bool) {
	const maxSymlinkHops = 40
	if hops > maxSymlinkHops || strings.HasPrefix(p, "/") || strings.IndexByte(p, 0) >= 0 {
		return "", false
	}
	segs := strings.Split(p, "/")
	var built []string
	for i, seg := range segs {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(built) == 0 {
				return "", false
			}
			built = built[:len(built)-1]
			continue
		}
		if isGitSeg(seg) {
			return "", false
		}
		built = append(built, seg)
		prefix := strings.Join(built, "/")
		rawTarget, isLink := lookupRepoLink(prefix, sortedKeys, rawLinks, foldCase)
		if !isLink {
			continue
		}
		if hops == maxSymlinkHops || rawTarget == "" || strings.HasPrefix(rawTarget, "/") || strings.IndexByte(rawTarget, 0) >= 0 {
			return "", false
		}
		joined := rawTarget
		if idx := strings.LastIndexByte(prefix, '/'); idx > 0 {
			joined = prefix[:idx] + "/" + rawTarget
		}
		if i+1 < len(segs) {
			joined += "/" + strings.Join(segs[i+1:], "/")
		}
		return evalRepoPath(joined, sortedKeys, rawLinks, foldCase, hops+1)
	}
	if len(built) == 0 {
		return ".", true
	}
	return strings.Join(built, "/"), true
}

func aliasesForPath(realPath string, mappings []symlinkMapping) ([]string, bool) {
	if realPath == "" {
		return nil, true
	}
	if len(mappings) == 0 {
		return []string{realPath}, true
	}
	seen := map[string]bool{realPath: true}
	out := []string{realPath}
	frontier := []aliasItem{{path: realPath}}
	complete := true
	for range maxAliasDepth {
		var next []aliasItem
		for _, item := range frontier {
			q := item.path
			for idx, m := range mappings {
				if slices.Contains(item.used, idx) {
					continue
				}
				alias := ""
				if m.target == "." {
					alias = m.link + "/" + q
				} else if suffix, exact, ok := matchPathPrefixFold(q, m.target); ok {
					if exact {
						alias = m.link
					} else {
						alias = m.link + suffix
					}
				}
				if alias == "" || seen[alias] {
					continue
				}
				if len(out) >= maxExpandedAliases {
					sort.Strings(out)
					return out, false
				}
				seen[alias] = true
				out = append(out, alias)
				usedNext := append(item.used[:len(item.used):len(item.used)], idx)
				next = append(next, aliasItem{path: alias, used: usedNext})
			}
		}
		if len(next) == 0 {
			frontier = nil
			break
		}
		frontier = next
	}
	if len(frontier) > 0 {
		complete = false
	}
	sort.Strings(out)
	return out, complete
}

func scrubSinglePath(p string) string {
	return clip(scrub(escapePath(scrub(p))), 300)
}

func scrubJoinedPaths(paths []string) string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			out = append(out, scrubSinglePath(p))
		}
	}
	return strings.Join(out, ", ")
}

func matchProtectedAliases(paths []string, mappings []symlinkMapping, protectedFn func([]string) []string) ([]string, error) {
	if protectedFn == nil || len(paths) == 0 {
		return nil, nil
	}
	var expanded []string
	for _, p := range paths {
		aliases, complete := aliasesForPath(p, mappings)
		if !complete {
			return nil, fmt.Errorf("refusing to publish %s: symlink alias expansion exceeded %d paths", scrubSinglePath(p), maxExpandedAliases)
		}
		expanded = append(expanded, aliases...)
	}
	hits := slices.Clone(protectedFn(expanded))
	slices.Sort(hits)
	return slices.Compact(hits), nil
}

func matchHeldAliases(paths []string, mappings []symlinkMapping, protectedFn, heldFn func([]string) []string) []string {
	if heldFn == nil || len(paths) == 0 {
		return nil
	}
	var hits []string
	for _, p := range paths {
		aliases, _ := aliasesForPath(p, mappings)
		if protectedFn != nil && len(protectedFn(aliases)) > 0 {
			continue
		}
		if direct := heldFn([]string{p}); len(direct) > 0 {
			hits = append(hits, direct...)
			continue
		}
		hits = append(hits, heldFn(aliases)...)
	}
	slices.Sort(hits)
	return slices.Compact(hits)
}

func realProtectedMatcher(mappings []symlinkMapping, protectedFn func([]string) []string) func([]string) []string {
	if protectedFn == nil || len(mappings) == 0 {
		return protectedFn
	}
	return func(paths []string) []string {
		var out []string
		for _, p := range paths {
			aliases, complete := aliasesForPath(p, mappings)
			if !complete || len(protectedFn(aliases)) > 0 {
				out = append(out, p)
			}
		}
		return out
	}
}

func realHeldMatcher(mappings []symlinkMapping, protectedFn, heldFn func([]string) []string) func([]string) []string {
	if heldFn == nil || len(mappings) == 0 {
		return heldFn
	}
	return func(paths []string) []string {
		var out []string
		for _, p := range paths {
			aliases, complete := aliasesForPath(p, mappings)
			if !complete {
				continue
			}
			if protectedFn != nil && len(protectedFn(aliases)) > 0 {
				continue
			}
			if len(heldFn(aliases)) > 0 {
				out = append(out, p)
			}
		}
		return out
	}
}
