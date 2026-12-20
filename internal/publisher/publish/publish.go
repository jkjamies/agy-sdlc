// Package publish moves a verified change onto GitHub in its owner's name,
// marked as the agent's work. It never touches the agent's checkout: it
// fetches the parent commit into a fresh directory, applies the patch, checks
// protected paths and credentials again, and pushes one commit. A push never
// overwrites anything: a new branch must not exist yet, and a fix round lands
// only while the branch still points at the commit the agent worked from.
package publish

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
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
	// OnBaseClone, when non-nil, runs once on a single-parent clone before push
	// so callers can read immutable files from Parent (BaseSHA) without a
	// second clone or trusting the agent's working tree.
	OnBaseClone func(repoDir, baseSHA string)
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
	if err := validateChange(ch); err != nil {
		return Pushed{}, err
	}
	remote := ch.Remote
	if remote == "" {
		remote = fmt.Sprintf("https://github.com/%s/%s.git", ch.Owner, ch.Repo)
	}
	origin, err := remoteOrigin(remote)
	if err != nil {
		return Pushed{}, err
	}
	g := gitRunner{dir: dir, token: token, origin: origin}
	names := []string{
		"GIT_AUTHOR_NAME=" + author.Login, "GIT_AUTHOR_EMAIL=" + author.Email(),
		"GIT_COMMITTER_NAME=" + committer.Login, "GIT_COMMITTER_EMAIL=" + committer.Email(),
	}
	var files, held []string
	var cleanMerge bool
	if ch.MergeParent != "" {
		files, held, cleanMerge, err = g.buildMergeCommit(ctx, remote, names, ch)
	} else {
		files, held, err = g.buildSingleParentCommit(ctx, remote, names, ch)
	}
	if err != nil {
		return Pushed{}, err
	}
	if ch.MergeParent == "" && ch.OnBaseClone != nil {
		ch.OnBaseClone(dir, ch.Parent)
	}
	if ch.BeforePush != nil {
		adopted, ok, err := g.prepareBeforePush(ctx, ch, files, held, cleanMerge)
		if err != nil {
			return Pushed{}, err
		}
		if ok {
			return adopted, nil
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
		return g.classifyPushError(ctx, ch, files, held, cleanMerge, err)
	}
	return Pushed{SHA: strings.TrimSpace(string(sha)), Files: files, Held: held, CleanMerge: cleanMerge}, nil
}

func validateChange(ch Change) error {
	isMerge := ch.MergeParent != ""
	switch {
	case !validChangeBranch(ch):
		return fmt.Errorf("branch %q is not an %s work branch", ch.Branch, BranchPrefix)
	case !shaPattern.MatchString(ch.Parent):
		return fmt.Errorf("parent %q is not a full commit SHA", ch.Parent)
	case isMerge && ch.NewBranch:
		return errors.New("a merge commit cannot create a new branch")
	case isMerge && !shaPattern.MatchString(ch.MergeParent):
		return fmt.Errorf("merge parent %q is not a full commit SHA", ch.MergeParent)
	case isMerge && ch.MergeParent == ch.Parent:
		return errors.New("merge parent must differ from parent")
	case !isMerge && len(ch.Patch) == 0:
		return errors.New("empty patch")
	case ch.Protected == nil:
		return errors.New("no protected-path check")
	}
	return nil
}

func (g gitRunner) prepareBeforePush(ctx context.Context, ch Change, files, held []string, cleanMerge bool) (Pushed, bool, error) {
	tip, terr := g.remoteTip(ctx, ch.Branch)
	switch {
	case terr != nil:
		return Pushed{}, false, fmt.Errorf("check %s before push: %w", ch.Branch, terr)
	case tip != "" && g.adoptable(ctx, tip):
		if err := ch.BeforePush(held); err != nil {
			return Pushed{}, false, err
		}
		return Pushed{SHA: tip, Files: files, Held: held, CleanMerge: cleanMerge, Adopted: true}, true, nil
	case ch.NewBranch && tip != "":
		return Pushed{}, false, fmt.Errorf("push %s: the branch already exists, at %s", ch.Branch, short(tip))
	case !ch.NewBranch && tip == "":
		return Pushed{}, false, fmt.Errorf("%w: %s is gone, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(ch.Parent))
	case !ch.NewBranch && tip != ch.Parent:
		return Pushed{}, false, fmt.Errorf("%w: %s is at %s, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(tip), short(ch.Parent))
	}
	if err := ch.BeforePush(held); err != nil {
		return Pushed{}, false, err
	}
	return Pushed{}, false, nil
}

func (g gitRunner) classifyPushError(ctx context.Context, ch Change, files, held []string, cleanMerge bool, pushErr error) (Pushed, error) {
	// Where the branch is now says why: an earlier attempt's push of
	// this very commit, a branch someone else moved, or neither, as when
	// the network or a rule refused it.
	tip, terr := g.remoteTip(ctx, ch.Branch)
	switch {
	case terr != nil:
		return Pushed{}, fmt.Errorf("push %s: %w", ch.Branch, pushErr)
	case tip != "" && g.adoptable(ctx, tip):
		return Pushed{SHA: tip, Files: files, Held: held, CleanMerge: cleanMerge, Adopted: true}, nil
	case ch.NewBranch && tip != "":
		return Pushed{}, fmt.Errorf("push %s (the branch already exists, at %s): %w", ch.Branch, short(tip), pushErr)
	case !ch.NewBranch && tip == "":
		return Pushed{}, fmt.Errorf("%w: %s is gone, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(ch.Parent))
	case !ch.NewBranch && tip != ch.Parent:
		return Pushed{}, fmt.Errorf("%w: %s is at %s, and the fix was made on %s", ErrBranchMoved, ch.Branch, short(tip), short(ch.Parent))
	case !ch.NewBranch && tip == ch.Parent:
		return Pushed{}, fmt.Errorf("push %s (%w): %w", ch.Branch, ErrPushRejected, pushErr)
	}
	return Pushed{}, fmt.Errorf("push %s: %w", ch.Branch, pushErr)
}
