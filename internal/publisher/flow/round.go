package flow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/publish"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

// maxFailures is how often a fix round may fail on the same commit before
// the pull request goes to a person. A failure leaves nothing on GitHub, so
// without a limit the same failing round would run on every trigger.
const maxFailures = 3

// PRReviewSeen carries deduplicated identifiers for CodeRabbit PR reviews,
// bot thread IDs, and thread disposition keys ("<nodeID>:<round>").
type PRReviewSeen struct {
	Heads        []string `json:"heads,omitempty"`
	Threads      []string `json:"threads,omitempty"`
	Dispositions []string `json:"dispositions,omitempty"`
}

// PRReviewObservation holds new CodeRabbit PR review telemetry deltas and
// newly observed identifiers so callers can mirror them onto store.Record.
type PRReviewObservation struct {
	Delta     task.ReviewStats
	Seen      PRReviewSeen
	Threads   []resolve.BotThread
	Telemetry resolve.ReviewTelemetry
}

// Plan is what planning a fix round decided.
type Plan struct {
	Owner, Repo string
	Number      int
	Decision    resolve.Decision
	// Task and TaskFile are set when a round was planned.
	Task     *task.Task
	TaskFile string
	// HandedOff means the pull request went to a person instead.
	HandedOff bool
	// MarkedReady means a draft transitioned to ready for review (Step 1)
	// without requesting human reviewers yet.
	MarkedReady bool
	// Promoted means Step 2 reviewer handoff completed on a ready pull
	// request: repository reviewers were requested and the ready note posted.
	Promoted bool
	// Asked means CodeRabbit was asked to review or verify a ready head.
	Asked bool
	// Unlabeled means the cap label (needs-human) was removed on GitHub
	// because the owner reviewed or commented to resume the pull request.
	Unlabeled bool
	Reason    string
	// ReviewTelemetry reports newly observed CodeRabbit PR review heads and
	// bot thread severities seen while reading the pull request.
	ReviewTelemetry PRReviewObservation
	// HumanReview summarizes human reviewer progress and approval readiness
	// on the pull request using structured facts only.
	HumanReview resolve.HumanReview
}

// RoundOptions adjusts how PlanRoundWith evaluates a pull request.
type RoundOptions struct {
	// Sync explicitly requests a base sync on a behind or conflicting pull
	// request, bypassing the conflict settle window and waiting gates.
	Sync bool
	// Risk is the ticket's normalized triage risk ("low", "medium", "high",
	// or "" for untriaged or adopted pull requests), used to gate ready-phase
	// @coderabbitai verify.
	Risk string
	// Seen carries prior PR review deduplication sets (e.g. from store.Record).
	Seen PRReviewSeen
}

// ErrActing marks a failure while acting on a review's decision on GitHub,
// such as making a draft ready, rather than while reading the pull request.
// Only these count toward handing the pull request to a person: a read that
// fails, as in an outage, is simply tried again on the next pass.
var ErrActing = errors.New("acting on GitHub")

func acting(err error) error { return fmt.Errorf("%w: %w", ErrActing, err) }

// reviewGrace is how long a ready pull request waits for CodeRabbit's review
// of a new head before handing off to reviewers without one. reviewSettle is
// how long CodeRabbit's summary of a review stands before the review counts,
// so the review's threads have landed. checkGrace is how long a draft waits
// before going ready, or a ready pull request waits before handing off to
// reviewers, with checks still running.
const (
	reviewGrace  = 30 * time.Minute
	reviewSettle = 2 * time.Minute
	checkGrace   = time.Hour
)

// PlanRound decides whether a pull request's review or base drift starts a
// fix or base-sync round, and plans it as a task file, or hands the pull
// request to a person. It never runs the agent: it needs the App's key to
// read the pull request and to hand it off, and the agent must run as a user
// that can't read that key.
func PlanRound(ctx context.Context, ac app.Config, cfg repoconfig.Config, dirs Dirs, number int) (Plan, error) {
	return PlanRoundWith(ctx, ac, cfg, dirs, number, RoundOptions{})
}

// PlanRoundWith is PlanRound with explicit options such as --sync.
func PlanRoundWith(ctx context.Context, ac app.Config, cfg repoconfig.Config, dirs Dirs, number int, opts RoundOptions) (Plan, error) {
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Owner: owner, Repo: repo, Number: number}
	locks := dirs.locks()
	// One resolver run at a time per pull request.
	release, err := lock.Acquire(locks, fmt.Sprintf("pr-%s-%d", cfg.Name, number))
	if err != nil {
		return p, err
	}
	defer release()

	recPath := dirs.prPath(cfg.Name, number, ac.Web, owner, repo)
	if err := checkPRAccount(recPath, ac.AccountID); err != nil {
		return p, err
	}

	// The agent acts as the owner, through the App, with their login.
	s := app.NewSession(ac)
	reader, _, err := s.Client(ctx)
	if err != nil {
		return p, err
	}
	pr, err := fetchPRWithChecks(ctx, reader, owner, repo, number, ac.CapLabel)
	if err != nil {
		return p, err
	}
	baseMerged, requiresCurrent, err := evaluateBaseDrift(ctx, reader, owner, repo, &pr)
	if err != nil {
		return p, err
	}
	now := time.Now()
	rec, err := headSeen(recPath, pr.HeadSHA, now)
	if err != nil {
		return p, err
	}
	origin := normalizeWebOrigin(ac.Web)
	fullName := prFullName(owner, repo)
	metaChanged := false
	if rec.Account == "" && ac.AccountID != "" {
		rec.Account = ac.AccountID
		metaChanged = true
	}
	if rec.Origin == "" && origin != "" {
		rec.Origin = origin
		metaChanged = true
	}
	if rec.FullName == "" && fullName != "" {
		rec.FullName = fullName
		metaChanged = true
	}
	if metaChanged {
		if err := writePRRecord(recPath, rec); err != nil {
			return p, err
		}
	}
	obs, err := observePRReviewTelemetry(recPath, pr, ac.ReviewBots, opts.Seen)
	if err != nil {
		return p, err
	}
	p.ReviewTelemetry = obs
	if strings.EqualFold(pr.State, "OPEN") {
		rec, err = observeDraftTransition(recPath, rec, pr.IsDraft, now)
		if err != nil {
			return p, err
		}
		rec, err = updateConflictSeen(recPath, rec, pr, baseMerged, now)
		if err != nil {
			return p, err
		}
	}
	policy := buildResolvePolicy(ac, cfg, pr, rec, opts, now, baseMerged, requiresCurrent)
	rr := &roundRunner{
		ac: ac, cfg: cfg, dirs: dirs, locks: locks,
		owner: owner, repo: repo, number: number,
		recPath: recPath, sess: s, reader: reader, now: now,
	}
	p, handled, err := rr.reconcilePendingHandoff(ctx, p, pr, policy, rec.Unreviewed)
	if handled || err != nil {
		return p, err
	}
	d := resolve.Decide(pr, policy)
	if decisionActs(d) && d.OwnerReviewAt.After(rec.OwnerReviewAt) {
		if err := setOwnerReviewAt(recPath, d.OwnerReviewAt); err != nil {
			return p, err
		}
		rec.OwnerReviewAt = d.OwnerReviewAt
	}
	if d.Act && rec.RoundSeq > 0 && rec.RoundSeqHead == pr.HeadSHA && rec.RoundSeq > d.Seq {
		d.Seq = rec.RoundSeq
	}
	p.Decision, p.Reason = d, d.Reason
	p.HumanReview = resolve.EvaluateHumanReview(pr, policy, d)
	if !decisionActs(d) {
		return rr.complete(p)
	}
	return rr.executeDecision(ctx, p, pr, rec, policy, d, opts)
}

func fetchPRWithChecks(ctx context.Context, reader githubapp.Client, owner, repo string, number int, capLabel string) (resolve.PR, error) {
	pr, err := resolve.Fetch(ctx, reader, owner, repo, number, capLabel)
	if err != nil {
		return pr, err
	}
	// Reading the head's checks takes the App's Checks and Commit statuses
	// permissions. Without them, or with more checks than are read, the pull
	// request is decided as one with none, as it was before the resolver
	// read them, and doctor says why.
	switch checks, err := resolve.FetchChecks(ctx, reader, owner, repo, number, pr.HeadSHA); {
	case err == nil:
		pr.Checks = checks
	case !githubapp.Forbidden(err) && !errors.Is(err, resolve.ErrChecksUnread):
		return pr, err
	}
	return pr, nil
}

func evaluateBaseDrift(ctx context.Context, reader githubapp.Client, owner, repo string, pr *resolve.PR) (bool, bool, error) {
	baseMerged := false
	if strings.EqualFold(pr.State, "OPEN") && !pr.CrossRepo && pr.BaseSHA != "" && pr.BaseSHA != pr.HeadSHA {
		switch {
		case strings.EqualFold(pr.Mergeable, "CONFLICTING"):
			behind, err := publish.Behind(ctx, reader, owner, repo, pr.BaseSHA, pr.HeadSHA)
			switch {
			case err == nil:
				baseMerged = !behind
			case !compareUnavailable(err):
				return false, false, err
			}
		case strings.EqualFold(pr.MergeState, "BEHIND"):
			pr.Behind = true
		default:
			behind, err := publish.Behind(ctx, reader, owner, repo, pr.BaseSHA, pr.HeadSHA)
			if err != nil && !githubapp.Forbidden(err) {
				return false, false, err
			}
			pr.Behind = behind
		}
	}
	// Whether its base requires a branch to be current matters only to one
	// behind it, and reading it can fail like any read: then it is left be.
	requiresCurrent := false
	if pr.Behind || strings.EqualFold(pr.MergeState, "BEHIND") {
		if must, err := publish.RequiresCurrent(ctx, reader, owner, repo, pr.BaseRef); err == nil {
			requiresCurrent = must
		}
	}
	return baseMerged, requiresCurrent, nil
}

func buildResolvePolicy(ac app.Config, cfg repoconfig.Config, pr resolve.PR, rec prRecord, opts RoundOptions, now time.Time, baseMerged, requiresCurrent bool) resolve.Policy {
	syncedBase := ""
	if baseMerged {
		syncedBase = pr.BaseSHA
	} else if rec.SyncedHead == pr.HeadSHA {
		syncedBase = rec.SyncedBase
	}
	completedSeq := rec.RoundSeq
	if rec.RoundSeq > 0 && rec.RoundSeqHead == pr.HeadSHA {
		completedSeq = rec.RoundSeq - 1
	}
	policy := resolve.Policy{
		AgentMarker: publish.AgentMarker, Reviewers: append([]string{ac.Owner}, ac.ReviewBots...), FollowUps: []string{ac.Owner},
		Teammates: teammates(cfg, ac.Owner),
		Owner:     ac.Owner, MaxRounds: ac.MaxRounds, CapLabel: ac.CapLabel, BranchPrefix: publish.BranchPrefix,
		Adopted: rec.Adopted, AllowedBranch: rec.Branch,
		HandoffMarker: publish.HandoffMarker, ReadyMarker: publish.ReadyMarker(pr.HeadSHA), ReadyMarkerPrefix: publish.ReadyMarkerPrefix,
		ReviewBot: resolve.ReviewBotFrom(ac.ReviewBots), HeadSeen: rec.At, ReadyAt: rec.ReadyAt, ReadyHandedOff: rec.ReadyHandedOff,
		Grace: reviewGrace, Settle: reviewSettle, Now: now,
		AskMarker: publish.AskMarker(pr.HeadSHA), AskedAt: rec.AskedAt,
		VerifyMarker: publish.VerifyMarker(pr.HeadSHA), VerifyMarkerPrefix: publish.VerifyMarkerPrefix, VerifyAskedAt: rec.VerifyAskedAt,
		Risk:         cmp.Or(opts.Risk, rec.Risk),
		IgnoreChecks: cfg.IgnoreChecks, CheckGrace: checkGrace, AnsweredChecks: rec.Answered, RequiresCurrent: requiresCurrent,
		ConflictFirstSeen: rec.ConflictFirstSeen, ConflictBaseSeen: rec.ConflictBaseSeen,
		SyncedBase: syncedBase, DraftSynced: rec.DraftSynced, RoundSeq: completedSeq,
		CleanMerge:     rec.CleanMergeHead != "" && rec.CleanMergeHead == pr.HeadSHA,
		ApprovedSyncAt: rec.ApprovedSyncAt, SyncCommentID: rec.SyncCommentID, SyncRecorded: rec.SyncedBase != "" || rec.SyncCommentID > 0, ForceSync: opts.Sync,
		OwnerCommentID: rec.OwnerCommentID, AnsweredCommentIDs: rec.AnsweredCommentIDs, OwnerReviewAt: rec.OwnerReviewAt,
		CheckMarker:   func(name string) string { return publish.CheckMarker(pr.HeadSHA, name) },
		CommentMarker: publish.CommentMarker,
	}
	// With CodeRabbit as the repository's review provider, the agent asks
	// CodeRabbit to review each unreviewed Ready head unless coderabbit_pr_off
	// is set; with review_provider "agy" or "off" (or legacy coderabbit_off),
	// it neither asks nor waits on CodeRabbit PR review.
	crProvider := cfg.EffectiveReviewProvider() == repoconfig.ReviewProviderCodeRabbit
	policy.AskReview = policy.ReviewBot != "" && crProvider && !cfg.CodeRabbitPROff
	policy.MinBotSeverity = cfg.CodeRabbitMinSeverity
	// CodeRabbit Verify is opt-in per repository and never posts when
	// review_provider is explicitly "agy" or "off" (legacy coderabbit_off +
	// coderabbit_verify continues to allow opt-in verify).
	rawProvider := strings.ToLower(strings.TrimSpace(cfg.ReviewProvider))
	policy.AskVerify = policy.ReviewBot != "" && cfg.CodeRabbitVerify &&
		rawProvider != repoconfig.ReviewProviderAgy &&
		rawProvider != repoconfig.ReviewProviderOff
	// A pull request that holds a change no automated review covers stays
	// a draft until the owner makes it ready.
	policy.Held = rec.Unreviewed
	return policy
}

func decisionActs(d resolve.Decision) bool {
	return d.Act || d.Cap || d.MarkReady || d.HandOffReview || d.Ask || d.AskVerify || d.Unlabel
}

// ObservePR reads pull request #number in cfg's repository and returns any newly
// observed CodeRabbit PR review heads and bot thread severities that have not
// yet been counted.
func ObservePR(ctx context.Context, ac app.Config, cfg repoconfig.Config, dirs Dirs, number int) (PRReviewObservation, error) {
	return ObservePRWith(ctx, ac, cfg, dirs, number, PRReviewSeen{})
}

// ObservePRWith is ObservePR with additional already-counted deduplication
// identifiers (e.g. mirrored from store.Record).
func ObservePRWith(ctx context.Context, ac app.Config, cfg repoconfig.Config, dirs Dirs, number int, prior PRReviewSeen) (PRReviewObservation, error) {
	if number < 1 {
		return PRReviewObservation{}, fmt.Errorf("pull request number %d must be at least 1", number)
	}
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
	if err != nil {
		return PRReviewObservation{}, err
	}
	release, err := lock.Acquire(dirs.locks(), fmt.Sprintf("pr-%s-%d", cfg.Name, number))
	if err != nil {
		return PRReviewObservation{}, err
	}
	defer release()
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return PRReviewObservation{}, err
	}
	pr, err := resolve.Fetch(ctx, client, owner, repo, number, ac.CapLabel)
	if err != nil {
		return PRReviewObservation{}, err
	}
	recPath := dirs.prPath(cfg.Name, number, ac.Web, owner, repo)
	obs, err := observePRReviewTelemetry(recPath, pr, ac.ReviewBots, prior)
	if err != nil {
		return PRReviewObservation{}, err
	}
	if err := recordObservedPRTelemetryFor(recPath, obs, normalizeWebOrigin(ac.Web), prFullName(owner, repo)); err != nil {
		return PRReviewObservation{}, err
	}
	return obs, nil
}

// Adopt takes over pull request #number in cfg's repository for the owner:
// it checks that the pull request is open, not from a fork, opened by the
// owner (or originally by the agent on a reconnect), not labeled for a
// person, and on a safe non-base branch; records it as adopted on its head
// branch; adds the agent-authored label; and posts a takeover note.
func Adopt(ctx context.Context, ac app.Config, cfg repoconfig.Config, dirs Dirs, number int, agentOpened bool) (resolve.PR, error) {
	if number < 1 {
		return resolve.PR{}, fmt.Errorf("pull request number %d must be at least 1", number)
	}
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
	if err != nil {
		return resolve.PR{}, err
	}
	release, err := lock.Acquire(dirs.locks(), fmt.Sprintf("pr-%s-%d", cfg.Name, number))
	if err != nil {
		return resolve.PR{}, err
	}
	defer release()

	recPath := dirs.prPath(cfg.Name, number, ac.Web, owner, repo)
	if err := checkPRAccount(recPath, ac.AccountID); err != nil {
		return resolve.PR{}, err
	}

	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return resolve.PR{}, err
	}
	pr, err := resolve.Fetch(ctx, client, owner, repo, number, ac.CapLabel)
	if err != nil {
		return resolve.PR{}, err
	}
	if err := validateAdoptPR(ac, cfg, number, pr, agentOpened); err != nil {
		return resolve.PR{}, err
	}
	rec, err := headSeen(recPath, pr.HeadSHA, time.Now())
	if err != nil {
		return resolve.PR{}, err
	}
	if !agentOpened && !rec.Adopted {
		for _, c := range pr.Comments {
			if c.DatabaseID > rec.OwnerCommentID {
				rec.OwnerCommentID = c.DatabaseID
			}
		}
		if !pr.IsDraft {
			rec.ReadyHandedOff = true
		}
	}
	if ac.AccountID != "" {
		rec.Account = ac.AccountID
	}
	rec.Origin = cmp.Or(rec.Origin, normalizeWebOrigin(ac.Web))
	rec.FullName = cmp.Or(rec.FullName, prFullName(owner, repo))
	rec.Adopted, rec.Branch = true, pr.HeadRef
	if err := writePRRecord(recPath, rec); err != nil {
		return resolve.PR{}, err
	}
	if !resolve.HasLabel(pr.Labels, publish.AgentLabel) {
		if err := publish.AddLabel(ctx, client, owner, repo, number, publish.AgentLabel); err != nil {
			return resolve.PR{}, err
		}
	}
	if err := publish.Comment(ctx, client, owner, repo, number, publish.TakeoverNote()); err != nil {
		return resolve.PR{}, err
	}
	return pr, nil
}

func validateAdoptPR(ac app.Config, cfg repoconfig.Config, number int, pr resolve.PR, agentOpened bool) error {
	if !strings.EqualFold(pr.State, "OPEN") {
		return fmt.Errorf("pull request #%d is %s, not open", number, strings.ToLower(pr.State))
	}
	if pr.CrossRepo {
		return fmt.Errorf("pull request #%d comes from a fork", number)
	}
	ownerAuthored := pr.AuthorType == "User" && strings.EqualFold(pr.Author, ac.Owner)
	if !ownerAuthored && !agentOpened {
		return fmt.Errorf("pull request #%d was opened by @%s, not @%s", number, pr.Author, ac.Owner)
	}
	if ac.CapLabel != "" && resolve.HasLabel(pr.Labels, ac.CapLabel) {
		return fmt.Errorf("pull request #%d is labeled %s; resolve what it needs and remove the label on GitHub before adopting", number, ac.CapLabel)
	}
	isBase := strings.EqualFold(pr.HeadRef, pr.BaseRef) || (cfg.BaseBranch != "" && strings.EqualFold(pr.HeadRef, cfg.BaseBranch))
	if !publish.ValidBranchName(pr.HeadRef) || isBase {
		return fmt.Errorf("pull request #%d is on branch %q, which cannot be adopted", number, pr.HeadRef)
	}
	return nil
}

// Disconnect posts a note on pull request #number in cfg's repository saying
// the agent has disconnected from it.
func Disconnect(ctx context.Context, ac app.Config, cfg repoconfig.Config, number int) error {
	if number < 1 {
		return fmt.Errorf("pull request number %d must be at least 1", number)
	}
	owner, repo, err := app.GitHubRepoFor(cfg.FullName, cfg.CloneURL, ac.Web)
	if err != nil {
		return err
	}
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return err
	}
	return publish.Comment(ctx, client, owner, repo, number, publish.DisconnectNote())
}

func compareUnavailable(err error) bool {
	if githubapp.Forbidden(err) {
		return true
	}
	var gh *githubapp.Error
	return errors.As(err, &gh) && gh.Status == http.StatusNotFound
}
