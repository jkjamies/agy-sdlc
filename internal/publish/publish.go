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
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/proc"
	"github.com/jkjamies/agy-sdlc/internal/secretscan"
)

// API is the GitHub calls the publisher makes, so tests can replace them.
type API interface {
	Do(ctx context.Context, method, path string, body, out any) error
}

// Writer is what changing a pull request needs: REST, and GraphQL for what
// only GraphQL offers, such as reading whether it is a draft.
type Writer interface {
	API
	GraphQL
}

// Account is a GitHub account a commit names: the owner, or the App's bot
// user.
type Account struct {
	Login string // such as "jkjamies", or "agy-sdlc[bot]" for the App's bot
	ID    int64
}

// Email is GitHub's noreply address for the account, which links a commit
// to it without showing anyone's own address.
func (a Account) Email() string { return fmt.Sprintf("%d+%s@users.noreply.github.com", a.ID, a.Login) }

// BotFor finds the bot account of the App the client's login came
// through. A user's token lists only that App's installations, so the
// first names it.
func BotFor(ctx context.Context, api API) (Account, error) {
	var inst struct {
		Installations []struct {
			AppSlug string `json:"app_slug"`
		} `json:"installations"`
	}
	if err := api.Do(ctx, "GET", "/user/installations?per_page=1", nil, &inst); err != nil {
		return Account{}, fmt.Errorf("find the App's installation: %w", err)
	}
	if len(inst.Installations) == 0 || inst.Installations[0].AppSlug == "" {
		return Account{}, errors.New("the App isn't installed anywhere this login can see")
	}
	login := inst.Installations[0].AppSlug + "[bot]"
	var user struct {
		ID int64 `json:"id"`
	}
	if err := api.Do(ctx, "GET", "/users/"+url.PathEscape(login), nil, &user); err != nil {
		return Account{}, fmt.Errorf("read the App's bot account: %w", err)
	}
	return Account{Login: login, ID: user.ID}, nil
}

// BranchPrefix starts every branch the framework pushes.
const BranchPrefix = "agy/"

var (
	branchPattern = regexp.MustCompile(`^agy/[A-Za-z0-9][A-Za-z0-9._-]{0,80}$`)
	shaPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	unsafeRef     = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	dots          = regexp.MustCompile(`\.{2,}`)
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

func validBranch(b string) bool {
	return branchPattern.MatchString(b) && !strings.Contains(b, "..") && !strings.HasSuffix(b, ".lock") && !strings.HasSuffix(b, ".")
}

// Change is one verified patch and where it lands.
type Change struct {
	Owner, Repo string
	Remote      string // defaults to https://github.com/<Owner>/<Repo>.git; tests use a local path
	Parent      string // the full SHA the patch was made against
	Branch      string
	// NewBranch creates Branch, which must not exist yet. Otherwise Branch
	// must still point at Parent, and the new commit fast-forwards it.
	NewBranch bool
	Message   string
	Patch     []byte
	// Protected returns which of the given paths are protected.
	Protected func(paths []string) []string
}

// ErrBranchMoved is a fix round's push refused because the branch is no
// longer where the fix was made: someone pushed to it, updated it or
// deleted it while the round ran. Nothing landed, and the fix is for a head
// the branch doesn't have, so the round is for planning again.
var ErrBranchMoved = errors.New("the branch moved")

// Pushed is the commit that landed.
type Pushed struct {
	SHA   string   `json:"sha"`
	Files []string `json:"files"`
	// Adopted means the branch already held this exact change, pushed by an
	// earlier attempt that stopped before it could record the push.
	Adopted bool `json:"adopted,omitempty"`
}

// Push applies the change to a fresh clone of its parent commit and pushes it
// as one commit, naming author and committer. dir must be an empty scratch
// directory. token acts as the owner, who must be able to push to Owner/Repo.
func Push(ctx context.Context, token string, author, committer Account, ch Change, dir string) (Pushed, error) {
	switch {
	case !validBranch(ch.Branch):
		return Pushed{}, fmt.Errorf("branch %q is not an %s work branch", ch.Branch, BranchPrefix)
	case !shaPattern.MatchString(ch.Parent):
		return Pushed{}, fmt.Errorf("parent %q is not a full commit SHA", ch.Parent)
	case len(ch.Patch) == 0:
		return Pushed{}, errors.New("empty patch")
	case ch.Protected == nil:
		return Pushed{}, errors.New("no protected-path check")
	}
	g := gitRunner{dir: dir, token: token}
	remote := ch.Remote
	if remote == "" {
		remote = fmt.Sprintf("https://github.com/%s/%s.git", ch.Owner, ch.Repo)
	}
	steps := [][]string{
		{"init", "--quiet", "--initial-branch", "agy-publish"},
		{"remote", "add", "origin", remote},
		{"fetch", "--quiet", "--depth", "1", "origin", ch.Parent},
		{"checkout", "--quiet", "--detach", "FETCH_HEAD"},
	}
	for _, args := range steps {
		if _, err := g.run(ctx, nil, args...); err != nil {
			return Pushed{}, err
		}
	}
	patchFile := filepath.Join(dir, ".git", "agy-change.patch")
	if err := os.WriteFile(patchFile, ch.Patch, 0o600); err != nil {
		return Pushed{}, err
	}
	if _, err := g.run(ctx, nil, "apply", "--index", "--whitespace=nowarn", patchFile); err != nil {
		return Pushed{}, fmt.Errorf("apply the patch to %s: %w", short(ch.Parent), err)
	}
	staged, err := g.staged(ctx)
	if err != nil {
		return Pushed{}, err
	}
	if len(staged) == 0 {
		return Pushed{}, errors.New("the patch changes nothing")
	}
	files := make([]string, 0, len(staged))
	var links []string
	for _, f := range staged {
		files = append(files, f.path)
		// A symlink can carry a protected path under another name: a
		// .claude link to an innocent directory puts hooks in .claude when
		// the branch is checked out. Submodules can point anywhere.
		if f.mode == "120000" || f.mode == "160000" || f.oldMode == "160000" {
			links = append(links, f.path)
		}
	}
	// The worker checked all of this already. The publisher checks again
	// because it is the last step before anything reaches GitHub.
	if len(links) > 0 {
		return Pushed{}, fmt.Errorf("refusing to publish symlinks or submodules: %s", strings.Join(links, ", "))
	}
	if hits := ch.Protected(files); len(hits) > 0 {
		return Pushed{}, fmt.Errorf("refusing to publish changes to protected paths: %s", strings.Join(hits, ", "))
	}
	if found, err := g.secrets(ctx, staged); err != nil {
		return Pushed{}, err
	} else if len(found) > 0 {
		return Pushed{}, fmt.Errorf("refusing to publish what looks like a credential: %s", strings.Join(found, "; "))
	}
	names := []string{
		"GIT_AUTHOR_NAME=" + author.Login, "GIT_AUTHOR_EMAIL=" + author.Email(),
		"GIT_COMMITTER_NAME=" + committer.Login, "GIT_COMMITTER_EMAIL=" + committer.Email(),
	}
	if _, err := g.run(ctx, names, "commit", "--quiet", "--no-verify", "-m", ch.Message); err != nil {
		return Pushed{}, err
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
			return Pushed{SHA: tip, Files: files, Adopted: true}, nil
		case ch.NewBranch && tip != "":
			return Pushed{}, fmt.Errorf("push %s (the branch already exists, at %s): %w", ch.Branch, short(tip), err)
		case !ch.NewBranch && tip == "":
			return Pushed{}, fmt.Errorf("%w: %s is gone, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(ch.Parent))
		case !ch.NewBranch && tip != ch.Parent:
			return Pushed{}, fmt.Errorf("%w: %s is at %s, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(tip), short(ch.Parent))
		}
		return Pushed{}, fmt.Errorf("push %s: %w", ch.Branch, err)
	}
	return Pushed{SHA: strings.TrimSpace(string(sha)), Files: files}, nil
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
	return errors.As(err, &gh) && gh.Status == 422 && strings.Contains(strings.ToLower(gh.Body), "draft pull requests are not supported")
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

const draftQuery = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    pullRequest(number:$number){
      id isDraft
      readied: timelineItems(first:1,itemTypes:[READY_FOR_REVIEW_EVENT,CONVERT_TO_DRAFT_EVENT]){nodes{__typename}}
    }
  }
}`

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
	tip, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	if tip != "" && !shaPattern.MatchString(tip) {
		return "", fmt.Errorf("the remote names %s's tip %q, which isn't a commit SHA", branch, tip)
	}
	return tip, nil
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
	path    string
}

// staged lists the staged changes against HEAD, with their file modes.
func (g gitRunner) staged(ctx context.Context) ([]stagedFile, error) {
	out, err := g.run(ctx, nil, "diff", "--cached", "--no-ext-diff", "--raw", "-z", "--no-renames", "HEAD")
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
		files = append(files, stagedFile{status: meta[4][0], oldMode: meta[0], mode: meta[1], path: fields[i+1]})
	}
	return files, nil
}

// secrets scans each added or changed file, as staged, against its version
// in the parent commit, and says which files gained a credential.
func (g gitRunner) secrets(ctx context.Context, files []stagedFile) ([]string, error) {
	var found []string
	for _, f := range files {
		if f.status == 'D' {
			continue
		}
		after, err := g.run(ctx, nil, "cat-file", "blob", ":0:"+f.path)
		if err != nil {
			return nil, err
		}
		var before []byte
		if f.status != 'A' {
			if before, err = g.run(ctx, nil, "cat-file", "blob", "HEAD:"+f.path); err != nil {
				return nil, err
			}
		}
		if rules := secretscan.Added(before, after); len(rules) > 0 {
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
