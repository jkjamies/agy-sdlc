package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
)

func pushWithGuards(ctx context.Context, client publish.GraphQL, tok string, author, me publish.Account, ch publish.Change, dirs Dirs, web, repoName string, t task.Task, owner, repo string, unreviewed, bypassed, protectedHeld, uiUnverified bool, onBaseClone func(repoDir, baseSHA string)) (publish.Pushed, error) {
	ch.OnBaseClone = onBaseClone
	var wasHeld, setHold bool
	var draftedID string
	prPath := ""
	if t.Kind == task.KindResolve {
		prPath = dirs.prPath(repoName, t.PR.Number, web, owner, repo)
		var err error
		wasHeld, err = heldAt(prPath)
		if err != nil {
			return publish.Pushed{}, err
		}
	}
	switch {
	case t.NoPR:
		ch.BeforePush = func(held []string) error {
			if len(held) == 0 {
				return nil
			}
			return fmt.Errorf("%s modifies review-held files (%s) and cannot push without a pull request", t.ID, scrubPaths(held))
		}
	case t.Kind == task.KindResolve:
		ch.BeforePush = func(held []string) error {
			needsDraft := len(held) > 0 || protectedHeld
			if !unreviewed && !bypassed && !uiUnverified && !needsDraft {
				return nil
			}
			if err := setUnreviewed(prPath); err != nil {
				return err
			}
			setHold = true
			if needsDraft {
				id, derr := publish.EnsureDraftState(ctx, client, owner, repo, t.PR.Number)
				if derr != nil {
					if !wasHeld {
						_ = clearUnreviewed(prPath)
					}
					setHold = false
					return derr
				}
				draftedID = id
			}
			return nil
		}
	}
	scratch, err := os.MkdirTemp(dirs.Own, "publish-")
	if err != nil {
		return publish.Pushed{}, err
	}
	defer os.RemoveAll(scratch)
	pushed, err := publish.Push(ctx, tok, author, me, ch, scratch)
	if err != nil {
		if setHold && !wasHeld && (errors.Is(err, publish.ErrBranchMoved) || errors.Is(err, publish.ErrPushRejected)) {
			_ = clearUnreviewed(prPath)
		}
		if draftedID != "" && t.PR != nil {
			return publish.Pushed{}, fmt.Errorf("pull request #%d was converted to draft before the failed push and remains a draft until retried or restored by the owner: %w", t.PR.Number, err)
		}
		return publish.Pushed{}, err
	}
	return pushed, nil
}

// authorship is whom a commit names as its author, and its message. The
// App's bot authors the agent's commits and the owner commits them, so the
// work is plainly the agent's under the owner's name. With mode "owner", for
// push rules that accept only people's addresses, the owner authors them
// too, and the bot is credited in a Co-authored-by trailer, in the trailer
// block the message ends with.
func authorship(mode string, bot, owner publish.Account, message string) (publish.Account, string) {
	if bot.Login == "" {
		return owner, message
	}
	if mode != "owner" {
		return bot, message
	}
	return owner, strings.TrimRight(message, "\n") + "\nCo-authored-by: " + bot.Login + " <" + bot.Email() + ">\n"
}

// change is the verified patch and where it goes. For a new task the parent
// must be a commit on the base branch, and for a 2-parent resolve merge the
// second parent must match the task's BaseSHA and sit on the base branch, so
// a doctored result can't bring in commits whose changes weren't checked.
func change(ctx context.Context, client githubapp.Client, t task.Task, res task.Result, out, owner, repo string, cfg repoconfig.Config) (publish.Change, error) {
	return changeForWeb(ctx, client, t, res, out, owner, repo, "", cfg)
}

func changeForWeb(ctx context.Context, client githubapp.Client, t task.Task, res task.Result, out, owner, repo, web string, cfg repoconfig.Config) (publish.Change, error) {
	patch, err := readPatchFile(out, res)
	if err != nil {
		return publish.Change{}, err
	}
	protectedFn, heldFn := changePathFilters(cfg, t.NoPR)
	ch := publish.Change{
		Owner:     owner,
		Repo:      repo,
		Remote:    app.HTTPSCloneURL(web, owner, repo),
		Patch:     patch,
		Protected: protectedFn,
		Held:      heldFn,
	}
	if t.Kind == task.KindResolve {
		return resolveChange(ctx, client, t, res, ch)
	}
	return newTaskChange(ctx, client, t, res, ch)
}

func readPatchFile(out string, res task.Result) ([]byte, error) {
	if res.Patch != "" {
		return os.ReadFile(filepath.Join(out, filepath.Base(res.Patch)))
	}
	if res.MergeParent == "" {
		return nil, errors.New("result.json names no patch")
	}
	return nil, nil
}

func changePathFilters(cfg repoconfig.Config, noPR bool) (func([]string) []string, func([]string) []string) {
	if !noPR {
		return cfg.Protected, cfg.Held
	}
	return func(paths []string) []string {
		combined := append(slices.Clone(cfg.Protected(paths)), cfg.Held(paths)...)
		slices.Sort(combined)
		return slices.Compact(combined)
	}, nil
}

func resolveChange(ctx context.Context, client githubapp.Client, t task.Task, res task.Result, ch publish.Change) (publish.Change, error) {
	if res.BaseSHA != t.PR.HeadSHA {
		return ch, fmt.Errorf("the fix was made on %s, not on the pull request's head %s", res.BaseSHA, t.PR.HeadSHA)
	}
	if err := verifyResolveMergeParent(ctx, client, t, res, &ch); err != nil {
		return ch, err
	}
	ch.Parent, ch.Branch = t.PR.HeadSHA, t.PR.HeadRef
	if ch.MergeParent != "" && t.PR.IsPureSync() {
		ch.Message = publish.SyncMessage(t, t.PR.Number, t.PR.Round, t.BaseRef)
	} else {
		ch.Message = publish.FixMessage(t, t.PR.Number, t.PR.Round)
	}
	ch.AdoptedBranch = !strings.HasPrefix(t.PR.HeadRef, publish.BranchPrefix)
	return ch, nil
}

func verifyResolveMergeParent(ctx context.Context, client githubapp.Client, t task.Task, res task.Result, ch *publish.Change) error {
	if t.PR.BaseSHA == "" {
		if res.MergeParent != "" {
			return fmt.Errorf("unexpected merge parent %q", res.MergeParent)
		}
		return nil
	}
	if res.MergeParent != t.PR.BaseSHA {
		return fmt.Errorf("the merge parent %q is not the task's base %s", res.MergeParent, t.PR.BaseSHA)
	}
	on, err := publish.OnBranch(ctx, client, ch.Owner, ch.Repo, t.BaseRef, res.MergeParent)
	if err != nil {
		return err
	}
	if !on {
		return fmt.Errorf("the merge parent %s is not on %s", res.MergeParent, t.BaseRef)
	}
	ch.MergeParent = res.MergeParent
	return nil
}

func newTaskChange(ctx context.Context, client githubapp.Client, t task.Task, res task.Result, ch publish.Change) (publish.Change, error) {
	on, err := publish.OnBranch(ctx, client, ch.Owner, ch.Repo, t.BaseRef, res.BaseSHA)
	if err != nil {
		return ch, err
	}
	if !on {
		return ch, fmt.Errorf("the change was made on %s, which is not on %s", res.BaseSHA, t.BaseRef)
	}
	ch.Parent, ch.Message = res.BaseSHA, publish.CommitMessage(t)
	if !t.NoPR {
		ch.Branch, ch.NewBranch = publish.BranchFor(t.Ticket.Key), true
		return ch, nil
	}
	ch.Branch = t.ScheduleBranch
	if ch.Branch == "" {
		ch.Branch = publish.BranchFor(t.Ticket.Key)
	}
	ch.NewBranch = t.BaseRef != ch.Branch
	return ch, nil
}
