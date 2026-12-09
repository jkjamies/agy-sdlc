package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/app"
	"github.com/jkjamies/agy-sdlc/internal/platform/githubapp"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/lock"
	"github.com/jkjamies/agy-sdlc/internal/platform/queue"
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
	Asked  bool
	Reason string
	// ReviewTelemetry reports newly observed CodeRabbit PR review heads and
	// bot thread severities seen while reading the pull request.
	ReviewTelemetry PRReviewObservation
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
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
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

	// The agent acts as the owner, through the App, with their login.
	s := app.NewSession(ac)
	reader, _, err := s.Client(ctx)
	if err != nil {
		return p, err
	}
	pr, err := resolve.Fetch(ctx, reader, owner, repo, number, ac.CapLabel)
	if err != nil {
		return p, err
	}
	// Reading the head's checks takes the App's Checks and Commit statuses
	// permissions. Without them, or with more checks than are read, the pull
	// request is decided as one with none, as it was before the resolver
	// read them, and doctor says why.
	switch checks, err := resolve.FetchChecks(ctx, reader, owner, repo, number, pr.HeadSHA); {
	case err == nil:
		pr.Checks = checks
	case !githubapp.Forbidden(err) && !errors.Is(err, resolve.ErrChecksUnread):
		return p, err
	}
	baseMerged := false
	if strings.EqualFold(pr.State, "OPEN") && !pr.CrossRepo && pr.BaseSHA != "" && pr.BaseSHA != pr.HeadSHA {
		switch {
		case strings.EqualFold(pr.Mergeable, "CONFLICTING"):
			behind, err := publish.Behind(ctx, reader, owner, repo, pr.BaseSHA, pr.HeadSHA)
			switch {
			case err == nil:
				baseMerged = !behind
			case !compareUnavailable(err):
				return p, err
			}
		case strings.EqualFold(pr.MergeState, "BEHIND"):
			pr.Behind = true
		default:
			behind, err := publish.Behind(ctx, reader, owner, repo, pr.BaseSHA, pr.HeadSHA)
			if err != nil && !githubapp.Forbidden(err) {
				return p, err
			}
			pr.Behind = behind
		}
	}
	now := time.Now()
	// Whether its base requires a branch to be current matters only to one
	// behind it, and reading it can fail like any read: then it is left be.
	requiresCurrent := false
	if pr.Behind || strings.EqualFold(pr.MergeState, "BEHIND") {
		if must, err := publish.RequiresCurrent(ctx, reader, owner, repo, pr.BaseRef); err == nil {
			requiresCurrent = must
		}
	}
	recPath := dirs.pr(cfg.Name, number)
	rec, err := headSeen(recPath, pr.HeadSHA, now)
	if err != nil {
		return p, err
	}
	obs, err := observePRReviewTelemetry(recPath, pr, ac.ReviewBots, opts.Seen)
	if err != nil {
		return p, err
	}
	p.ReviewTelemetry = obs
	if strings.EqualFold(pr.State, "OPEN") {
		rec, err = updateConflictSeen(recPath, rec, pr, baseMerged, now)
		if err != nil {
			return p, err
		}
	}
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
		Risk:         opts.Risk,
		IgnoreChecks: cfg.IgnoreChecks, CheckGrace: checkGrace, AnsweredChecks: rec.Answered, RequiresCurrent: requiresCurrent,
		ConflictFirstSeen: rec.ConflictFirstSeen, ConflictBaseSeen: rec.ConflictBaseSeen,
		SyncedBase: syncedBase, DraftSynced: rec.DraftSynced, RoundSeq: completedSeq,
		CleanMerge:     rec.CleanMergeHead != "" && rec.CleanMergeHead == pr.HeadSHA,
		ApprovedSyncAt: rec.ApprovedSyncAt, SyncCommentID: rec.SyncCommentID, SyncRecorded: rec.SyncedBase != "" || rec.SyncCommentID > 0, ForceSync: opts.Sync,
		OwnerCommentID: rec.OwnerCommentID, AnsweredCommentIDs: rec.AnsweredCommentIDs, OwnerReviewAt: rec.OwnerReviewAt,
		CheckMarker:   func(name string) string { return publish.CheckMarker(pr.HeadSHA, name) },
		CommentMarker: publish.CommentMarker,
	}
	// With CodeRabbit enabled, the agent asks CodeRabbit to review each
	// unreviewed Ready head; with coderabbit_off, it neither asks nor waits.
	policy.AskReview = policy.ReviewBot != "" && !cfg.CodeRabbitOff
	// CodeRabbit Verify is opt-in per repository and runs once on Ready for
	// medium/high risk tickets when CodeRabbit is among the review bots.
	policy.AskVerify = policy.ReviewBot != "" && cfg.CodeRabbitVerify
	// A pull request that holds a change no CodeRabbit review covers stays
	// a draft until the owner makes it ready.
	policy.Held = rec.Unreviewed
	// Each write takes the login's token afresh, renewed if it's due.
	writer := func() (githubapp.Client, error) {
		c, _, err := s.Client(ctx)
		return c, err
	}
	complete := func() (Plan, error) {
		if err := recordObservedPRTelemetry(recPath, p.ReviewTelemetry); err != nil {
			return p, err
		}
		return p, nil
	}
	handOff := func(why string) (Plan, error) {
		// Recorded first: the label it adds stops the resolver deciding
		// again, so a handoff cut short is finished from the record.
		if err := setHandoff(recPath, why); err != nil {
			return p, err
		}
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := publish.Escalate(ctx, w, owner, repo, number, ac.CapLabel, ac.Owner, publish.Handoff(why, nil), rec.Unreviewed); err != nil {
			return p, acting(err)
		}
		if err := setHandoff(recPath, ""); err != nil {
			return p, err
		}
		p.HandedOff, p.Reason = true, why
		return complete()
	}
	pending, err := pendingHandoff(recPath)
	if err != nil {
		return p, err
	}
	if pending != "" {
		if resolve.Unfinished(pr, policy) {
			return handOff(pending)
		}
		// It finished but for its record, or no longer applies: the label
		// never went on or came off, the owner reviewed since, or the pull
		// request closed. Decide afresh.
		if err := setHandoff(recPath, ""); err != nil {
			return p, err
		}
	}
	d := resolve.Decide(pr, policy)
	if (d.Act || d.Cap || d.MarkReady || d.HandOffReview || d.Ask || d.AskVerify) && d.OwnerReviewAt.After(rec.OwnerReviewAt) {
		if err := setOwnerReviewAt(recPath, d.OwnerReviewAt); err != nil {
			return p, err
		}
		rec.OwnerReviewAt = d.OwnerReviewAt
	}
	if d.Act && rec.RoundSeq > 0 && rec.RoundSeqHead == pr.HeadSHA && rec.RoundSeq > d.Seq {
		d.Seq = rec.RoundSeq
	}
	p.Decision, p.Reason = d, d.Reason
	if !d.Act && !d.Cap && !d.MarkReady && !d.HandOffReview && !d.Ask && !d.AskVerify {
		return complete()
	}
	if d.Ask || d.AskVerify {
		postAsk := func(body string, save func(string, time.Time) error) error {
			if err := publish.CheckOutgoing(body); err != nil {
				return err
			}
			w, err := writer()
			if err != nil {
				return acting(err)
			}
			if err := publish.Comment(ctx, w, owner, repo, number, body); err != nil {
				return acting(err)
			}
			p.Asked = true
			return save(recPath, now)
		}
		if d.Ask {
			if err := postAsk(publish.AskCodeRabbit(pr.HeadSHA), setAsked); err != nil {
				return p, err
			}
		}
		if d.AskVerify {
			if err := postAsk(publish.AskCodeRabbitVerify(pr.HeadSHA), setVerifyAsked); err != nil {
				return p, err
			}
		}
		return complete()
	}
	if d.MarkReady {
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		// Recorded first: if MarkReady succeeds on GitHub before a local
		// error or crash, the next pass still sees the Ready transition time
		// rather than losing the Ready-phase grace window; if MarkReady fails
		// and the pull request stays a draft, the next retry overwrites it.
		if err := setReadyAt(recPath, now); err != nil {
			return p, err
		}
		if err := publish.MarkReady(ctx, w, pr.ID); err != nil {
			return p, acting(err)
		}
		p.MarkedReady, p.Reason = true, d.Reason
		return complete()
	}
	if d.HandOffReview {
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := handOffReview(ctx, w, owner, repo, pr, cfg.ReviewersBut(ac.Owner), d); err != nil {
			return p, acting(err)
		}
		p.Promoted, p.Reason = true, "ready for review: "+d.Reason
		if err := setReadyHandedOff(recPath); err != nil {
			return p, err
		}
		return complete()
	}
	if d.Cap {
		return handOff(capHandoffWhy(d, owner, repo, number))
	}

	full := cfg.WithDefaults()
	if err := full.Validate(); err != nil {
		return p, fmt.Errorf("repo config %s: %w", cfg.Name, err)
	}
	t := resolveTask(ac, full, pr, d)
	t.Issued = now
	if err := t.Validate(); err != nil {
		return p, fmt.Errorf("resolve task: %w", err)
	}
	releaseTask, err := lock.Acquire(locks, "task-"+t.ID)
	if err != nil {
		return p, err
	}
	defer releaseTask()
	tasks := dirs.tasks()
	if err := os.MkdirAll(tasks, layout.DirMode); err != nil {
		return p, err
	}
	name := strings.ToLower(t.ID)
	attemptsPath := filepath.Join(tasks, name+".attempts.json")
	a, err := countFailure(attemptsPath, dirs.out(t.ID), t)
	if err != nil {
		return p, err
	}
	syncBase := ""
	if pureSyncTask(t) {
		syncBase = t.PR.BaseSHA
	}
	if d.Unlabel && a.Failures > 0 {
		// The owner's review restarts the round: earlier failures don't count.
		a = attempts{HeadSHA: t.PR.HeadSHA, BaseSHA: syncBase, Counted: a.Counted}
		if err := writeJSON(attemptsPath, a); err != nil {
			return p, err
		}
	}
	if a.Failures >= maxFailures {
		if pureSyncTask(t) {
			return handOff(fmt.Sprintf("Base sync %d failed %d times on %s with %s (%s). The last failure: %s",
				t.PR.Round, a.Failures, pr.HeadSHA, pr.BaseRef, t.PR.BaseSHA, a.Reason))
		}
		return handOff(fmt.Sprintf("Fix round %d failed %d times on %s. The last failure: %s", t.PR.Round, a.Failures, pr.HeadSHA, a.Reason))
	}
	if d.Unlabel {
		w, err := writer()
		if err != nil {
			return p, acting(err)
		}
		if err := publish.Unlabel(ctx, w, owner, repo, number, ac.CapLabel); err != nil {
			return p, acting(fmt.Errorf("take the %s label off: %w", ac.CapLabel, err))
		}
	}
	headReviewed := !pr.IsDraft && resolve.HeadReviewed(pr, policy.ReviewBot, now, reviewSettle)
	if err := recordPlannedRound(recPath, pr.HeadSHA, pr.IsDraft, headReviewed, t.ID, d, opts.Sync); err != nil {
		return p, err
	}
	taskFile := filepath.Join(tasks, name+".json")
	if err := writeJSON(taskFile, t); err != nil {
		return p, err
	}
	p.Task, p.TaskFile = &t, taskFile
	return complete()
}

// handOffReview completes Step 2 on a ready pull request: checks the ready
// note before anything is written, requests the repository's reviewers, and
// posts the ready note. Requesting reviewers runs before posting the note so
// a retry after a partial failure never posts duplicate notes.
func handOffReview(ctx context.Context, w githubapp.Client, owner, repo string, pr resolve.PR, reviewers []string, d resolve.Decision) error {
	body := publish.ReadyNote(pr.HeadSHA, d.Note)
	if err := publish.CheckOutgoing(body); err != nil {
		return err
	}
	if err := publish.RequestReview(ctx, w, owner, repo, pr.Number, reviewers); err != nil {
		return err
	}
	return publish.Comment(ctx, w, owner, repo, pr.Number, body)
}

// prRecord is the publisher's own state for one pull request: when the
// resolver first saw its head, when Step 1 marked it ready, whether Step 2
// reviewer handoff completed, when CodeRabbit was asked, a handoff it started
// and hasn't finished, and whether it holds a change waiting on owner review.
type prRecord struct {
	HeadSHA        string    `json:"head_sha"`
	At             time.Time `json:"at"`
	ReadyAt        time.Time `json:"ready_at,omitzero"`
	ReadyHandedOff bool      `json:"ready_handed_off,omitempty"`
	AskedAt        time.Time `json:"asked_at,omitzero"`
	VerifyAskedAt  time.Time `json:"verify_asked_at,omitzero"`
	Handoff        string    `json:"handoff,omitempty"`
	// Unreviewed is set once the publisher has pushed a change no
	// CodeRabbit review covers, for good: the pull request holds it.
	Unreviewed bool `json:"unreviewed,omitempty"`
	// Answered are the checks, by name, the agent answered on HeadSHA, so
	// none is taken up again on it, though the comment that answered them
	// is no longer among the recent ones.
	Answered []string `json:"answered_checks,omitempty"`
	// Adopted says the owner handed this pull request to the framework, on
	// Branch, which need not start with publish.BranchPrefix.
	Adopted bool   `json:"adopted,omitempty"`
	Branch  string `json:"branch,omitempty"`

	// Conflict settle window state for HeadSHA:
	ConflictHead      string    `json:"conflict_head,omitempty"`
	ConflictFirstSeen time.Time `json:"conflict_first_seen,omitzero"`
	ConflictBaseSHA   string    `json:"conflict_base_sha,omitempty"`
	ConflictBaseSeen  time.Time `json:"conflict_base_seen,omitzero"`

	// Completed base-sync watermarks:
	SyncedHead         string    `json:"synced_head,omitempty"`
	SyncedBase         string    `json:"synced_base,omitempty"`
	SyncedDraft        bool      `json:"synced_draft,omitempty"`
	DraftSynced        bool      `json:"draft_synced,omitempty"`
	ReviewedHead       string    `json:"reviewed_head,omitempty"`
	CleanMergeHead     string    `json:"clean_merge_head,omitempty"`
	ApprovedSyncAt     time.Time `json:"approved_sync_at,omitzero"`
	SyncCommentID      int64     `json:"sync_comment_id,omitempty"`
	OwnerCommentID     int64     `json:"owner_comment_id,omitempty"`
	AnsweredCommentIDs []int64   `json:"answered_comment_ids,omitempty"`
	OwnerReviewAt      time.Time `json:"owner_review_at,omitzero"`

	// Monotonic round sequence number across the pull request's lifetime, plus
	// the head commit for which RoundSeq is currently planned and not yet
	// completed (so retries on the same head keep the same task ID).
	RoundSeq     int    `json:"round_seq,omitempty"`
	RoundSeqHead string `json:"round_seq_head,omitempty"`

	// Pending sync metadata recorded when PlanRoundWith plans a sync task,
	// promoted into the watermarks above once Publish pushes its merge commit:
	PlannedSyncTask      string    `json:"planned_sync_task,omitempty"`
	PlannedDraftSync     bool      `json:"planned_draft_sync,omitempty"`
	PlannedSyncDraft     bool      `json:"planned_sync_draft,omitempty"`
	PlannedApprovedAt    time.Time `json:"planned_approved_at,omitzero"`
	PlannedSyncCommentID int64     `json:"planned_sync_comment_id,omitempty"`

	// Deduplicated CodeRabbit PR review telemetry identifiers already counted:
	CountedHeads        []string `json:"counted_heads,omitempty"`
	CountedThreads      []string `json:"counted_threads,omitempty"`
	CountedDispositions []string `json:"counted_dispositions,omitempty"`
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
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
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
	recPath := dirs.pr(cfg.Name, number)
	obs, err := observePRReviewTelemetry(recPath, pr, ac.ReviewBots, prior)
	if err != nil {
		return PRReviewObservation{}, err
	}
	if err := recordObservedPRTelemetry(recPath, obs); err != nil {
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
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return resolve.PR{}, err
	}
	release, err := lock.Acquire(dirs.locks(), fmt.Sprintf("pr-%s-%d", cfg.Name, number))
	if err != nil {
		return resolve.PR{}, err
	}
	defer release()

	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return resolve.PR{}, err
	}
	pr, err := resolve.Fetch(ctx, client, owner, repo, number, ac.CapLabel)
	if err != nil {
		return resolve.PR{}, err
	}
	if !strings.EqualFold(pr.State, "OPEN") {
		return resolve.PR{}, fmt.Errorf("pull request #%d is %s, not open", number, strings.ToLower(pr.State))
	}
	if pr.CrossRepo {
		return resolve.PR{}, fmt.Errorf("pull request #%d comes from a fork", number)
	}
	ownerAuthored := pr.AuthorType == "User" && strings.EqualFold(pr.Author, ac.Owner)
	if !ownerAuthored && !agentOpened {
		return resolve.PR{}, fmt.Errorf("pull request #%d was opened by @%s, not @%s", number, pr.Author, ac.Owner)
	}
	if ac.CapLabel != "" && resolve.HasLabel(pr.Labels, ac.CapLabel) {
		return resolve.PR{}, fmt.Errorf("pull request #%d is labeled %s; resolve what it needs and remove the label on GitHub before adopting", number, ac.CapLabel)
	}
	isBase := strings.EqualFold(pr.HeadRef, pr.BaseRef) || (cfg.BaseBranch != "" && strings.EqualFold(pr.HeadRef, cfg.BaseBranch))
	if !publish.ValidBranchName(pr.HeadRef) || isBase {
		return resolve.PR{}, fmt.Errorf("pull request #%d is on branch %q, which cannot be adopted", number, pr.HeadRef)
	}
	recPath := dirs.pr(cfg.Name, number)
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

// Disconnect posts a note on pull request #number in cfg's repository saying
// the agent has disconnected from it.
func Disconnect(ctx context.Context, ac app.Config, cfg repoconfig.Config, number int) error {
	if number < 1 {
		return fmt.Errorf("pull request number %d must be at least 1", number)
	}
	owner, repo, err := app.GitHubRepo(cfg.CloneURL)
	if err != nil {
		return err
	}
	client, _, err := app.NewSession(ac).Client(ctx)
	if err != nil {
		return err
	}
	return publish.Comment(ctx, client, owner, repo, number, publish.DisconnectNote())
}

func readPRRecord(path string) (prRecord, error) {
	var r prRecord
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("parse %s: %w", path, err)
	}
	return r, nil
}

func writePRRecord(path string, r prRecord) error {
	if err := os.MkdirAll(filepath.Dir(path), layout.DirMode); err != nil {
		return err
	}
	return writeJSON(path, r)
}

// headSeen returns the record for head: when it was first seen, recording
// now if it is new, and when CodeRabbit was asked about it. A time ahead of
// now, left by a clock that went back, starts again from now. A handoff in
// progress and VerifyAskedAt (once per pull request) carry over to a new head.
func headSeen(path, head string, now time.Time) (prRecord, error) {
	r, err := readPRRecord(path)
	if err != nil {
		return r, err
	}
	if r.HeadSHA == head && !r.At.IsZero() && !r.At.After(now) {
		if r.AskedAt.After(now) {
			r.AskedAt = time.Time{}
		}
		if r.VerifyAskedAt.After(now) {
			r.VerifyAskedAt = time.Time{}
		}
		if r.ReadyAt.After(now) {
			r.ReadyAt = time.Time{}
		}
		return r, nil
	}
	if r.VerifyAskedAt.After(now) {
		r.VerifyAskedAt = time.Time{}
	}
	if r.ReadyAt.After(now) {
		r.ReadyAt = time.Time{}
	}
	r.HeadSHA, r.At, r.AskedAt, r.Answered = head, now, time.Time{}, nil
	if r.RoundSeqHead != head {
		r.RoundSeqHead = ""
	}
	return r, writePRRecord(path, r)
}

func compareUnavailable(err error) bool {
	if githubapp.Forbidden(err) {
		return true
	}
	var gh *githubapp.Error
	return errors.As(err, &gh) && gh.Status == http.StatusNotFound
}

func updateConflictSeen(path string, r prRecord, pr resolve.PR, baseMerged bool, now time.Time) (prRecord, error) {
	if strings.EqualFold(pr.Mergeable, "UNKNOWN") || pr.Mergeable == "" {
		return r, nil
	}
	if strings.EqualFold(pr.Mergeable, "CONFLICTING") && !baseMerged {
		if pr.BaseSHA == "" || pr.BaseSHA == pr.HeadSHA {
			return r, nil
		}
		if r.ConflictHead != pr.HeadSHA || r.ConflictFirstSeen.IsZero() || r.ConflictFirstSeen.After(now) {
			r.ConflictHead, r.ConflictFirstSeen = pr.HeadSHA, now
			r.ConflictBaseSHA, r.ConflictBaseSeen = pr.BaseSHA, now
			return r, writePRRecord(path, r)
		}
		if r.ConflictBaseSHA != pr.BaseSHA || r.ConflictBaseSeen.IsZero() || r.ConflictBaseSeen.After(now) {
			r.ConflictBaseSHA, r.ConflictBaseSeen = pr.BaseSHA, now
			return r, writePRRecord(path, r)
		}
		return r, nil
	}
	if r.ConflictHead != "" {
		r.ConflictHead, r.ConflictFirstSeen = "", time.Time{}
		r.ConflictBaseSHA, r.ConflictBaseSeen = "", time.Time{}
		return r, writePRRecord(path, r)
	}
	return r, nil
}

func capHandoffWhy(d resolve.Decision, owner, repo string, number int) string {
	if len(d.Comments) == 0 {
		return d.Reason
	}
	var b strings.Builder
	b.WriteString(d.Reason)
	b.WriteString(". Unanswered owner comments:")
	for _, c := range d.Comments {
		snippet := oneLine(publish.Scrub(c.Body), 120)
		if c.DatabaseID > 0 {
			fmt.Fprintf(&b, "\n- https://github.com/%s/%s/pull/%d#issuecomment-%d: %s", owner, repo, number, c.DatabaseID, snippet)
		} else {
			fmt.Fprintf(&b, "\n- comment: %s", snippet)
		}
	}
	return b.String()
}

func recordPlannedRound(path, headSHA string, prIsDraft, headReviewed bool, taskID string, d resolve.Decision, forceSync bool) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	if d.Seq > r.RoundSeq {
		r.RoundSeq = d.Seq
	}
	if d.OwnerReviewAt.After(r.OwnerReviewAt) {
		r.OwnerReviewAt = d.OwnerReviewAt
	}
	r.RoundSeqHead = headSHA
	if headReviewed && headSHA != "" {
		r.ReviewedHead = headSHA
	}
	if d.BaseSHA != "" {
		draftSync := d.DraftSync && d.SyncCommentID == 0 && !forceSync
		r.PlannedSyncTask, r.PlannedDraftSync, r.PlannedSyncDraft = taskID, draftSync, prIsDraft
		r.PlannedApprovedAt, r.PlannedSyncCommentID = d.ApprovedAt, d.SyncCommentID
	} else if r.PlannedSyncTask != "" {
		r.PlannedSyncTask, r.PlannedDraftSync, r.PlannedSyncDraft = "", false, false
		r.PlannedApprovedAt, r.PlannedSyncCommentID = time.Time{}, 0
	}
	return writePRRecord(path, r)
}

func finishRoundRecord(path string, round int) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	if round > r.RoundSeq {
		r.RoundSeq = round
	}
	r.RoundSeqHead = ""
	return writePRRecord(path, r)
}

func finishSyncRecord(path string, t task.Task, res task.Result, commit string, verifiedCleanMerge bool) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	if t.PR != nil && t.PR.Round > r.RoundSeq {
		r.RoundSeq = t.PR.Round
	}
	r.RoundSeqHead = ""
	sameSyncedHead := commit != "" && r.SyncedHead == commit && r.PlannedSyncTask != t.ID
	isDraftSync := (r.PlannedSyncTask == t.ID && (r.PlannedDraftSync || r.PlannedSyncDraft)) || (sameSyncedHead && r.SyncedDraft)
	r.SyncedHead, r.SyncedBase, r.SyncedDraft = commit, res.MergeParent, isDraftSync
	r.ConflictHead, r.ConflictFirstSeen = "", time.Time{}
	r.ConflictBaseSHA, r.ConflictBaseSeen = "", time.Time{}
	pureVerifiedClean := verifiedCleanMerge && res.CleanMerge && t.PR != nil && t.PR.IsPureSync()
	priorHeadReviewed := t.PR != nil && t.PR.HeadSHA != "" && (r.ReviewedHead == t.PR.HeadSHA || slices.Contains(r.CountedHeads, t.PR.HeadSHA) || r.CleanMergeHead == t.PR.HeadSHA)
	if pureVerifiedClean && !isDraftSync && (priorHeadReviewed || (commit != "" && r.CleanMergeHead == commit)) {
		r.CleanMergeHead = commit
	} else if r.CleanMergeHead == commit {
		r.CleanMergeHead = ""
	}
	if r.PlannedSyncTask == t.ID {
		if r.PlannedDraftSync {
			r.DraftSynced = true
		}
		if r.PlannedApprovedAt.After(r.ApprovedSyncAt) {
			r.ApprovedSyncAt = r.PlannedApprovedAt
		}
		if r.PlannedSyncCommentID > r.SyncCommentID {
			r.SyncCommentID = r.PlannedSyncCommentID
		}
		r.PlannedSyncTask, r.PlannedDraftSync, r.PlannedSyncDraft = "", false, false
		r.PlannedApprovedAt, r.PlannedSyncCommentID = time.Time{}, 0
	}
	return writePRRecord(path, r)
}

// setAnswered records the checks, by name, the agent answered on head, the
// head the record is of.
func setAnswered(path, head string, names []string) error {
	r, err := readPRRecord(path)
	if err != nil || r.HeadSHA != head {
		return err
	}
	for _, name := range names {
		if !slices.ContainsFunc(r.Answered, func(a string) bool { return strings.EqualFold(a, name) }) {
			r.Answered = append(r.Answered, name)
		}
	}
	return writePRRecord(path, r)
}

const maxAnsweredCommentIDs = 256

// setAnsweredComments records the top-level owner comments the agent answered,
// advancing OwnerCommentID contiguously when no earlier comment was skipped
// and recording higher IDs in AnsweredCommentIDs when skippedBelow > 0.
func setAnsweredComments(path string, ids []int64, skippedBelow int64) error {
	if path == "" || len(ids) == 0 {
		return nil
	}
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	changed := false
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if skippedBelow > 0 && id > skippedBelow {
			if id > r.OwnerCommentID && !slices.Contains(r.AnsweredCommentIDs, id) {
				r.AnsweredCommentIDs = append(r.AnsweredCommentIDs, id)
				changed = true
			}
			continue
		}
		if id > r.OwnerCommentID {
			r.OwnerCommentID = id
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if len(r.AnsweredCommentIDs) > 0 {
		var kept []int64
		for _, id := range r.AnsweredCommentIDs {
			if id > r.OwnerCommentID {
				kept = append(kept, id)
			}
		}
		slices.Sort(kept)
		kept = slices.Compact(kept)
		if len(kept) > maxAnsweredCommentIDs {
			kept = kept[len(kept)-maxAnsweredCommentIDs:]
		}
		r.AnsweredCommentIDs = kept
	}
	return writePRRecord(path, r)
}

// setAsked records that CodeRabbit was asked to review the head, at now.
func setAsked(path string, now time.Time) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.AskedAt = now
	return writePRRecord(path, r)
}

// setVerifyAsked records that CodeRabbit was asked to verify the head, at now.
func setVerifyAsked(path string, now time.Time) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.VerifyAskedAt = now
	return writePRRecord(path, r)
}

// setReadyAt records when Step 1 marked the draft pull request ready for review.
func setReadyAt(path string, now time.Time) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.ReadyAt = now
	return writePRRecord(path, r)
}

// setReadyHandedOff records that Step 2 reviewer handoff has completed.
func setReadyHandedOff(path string) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.ReadyHandedOff = true
	return writePRRecord(path, r)
}

func setOwnerReviewAt(path string, at time.Time) error {
	if at.IsZero() {
		return nil
	}
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	if !at.After(r.OwnerReviewAt) {
		return nil
	}
	r.OwnerReviewAt = at
	return writePRRecord(path, r)
}

// setUnreviewed records that the pull request holds a change no
// CodeRabbit review covers.
func setUnreviewed(path string) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.Unreviewed = true
	return writePRRecord(path, r)
}

func clearUnreviewed(path string) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	if !r.Unreviewed {
		return nil
	}
	r.Unreviewed = false
	return writePRRecord(path, r)
}

// held reports whether a pull request holds a change no CodeRabbit review
// covers, which keeps a draft one for the owner.
func (d Dirs) held(repo string, number int) (bool, error) {
	r, err := readPRRecord(d.pr(repo, number))
	return r.Unreviewed, err
}

// pendingHandoff is why a handoff that started hasn't finished, or "".
func pendingHandoff(path string) (string, error) {
	r, err := readPRRecord(path)
	return r.Handoff, err
}

// setHandoff records why a handoff started, or with "" that it finished.
func setHandoff(path, why string) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.Handoff = why
	return writePRRecord(path, r)
}

// attempts counts the failed runs of one fix or base-sync round on one
// (HeadSHA, BaseSHA) pair.
type attempts struct {
	HeadSHA  string    `json:"head_sha"`
	BaseSHA  string    `json:"base_sha,omitempty"`
	Failures int       `json:"failures"`
	Counted  time.Time `json:"counted"` // when the last counted failure finished
	Reason   string    `json:"reason"`
}

func pureSyncTask(t task.Task) bool {
	return t.PR != nil && t.PR.IsPureSync()
}

// countFailure records the round's last result if it failed and hasn't been
// counted yet. Fix rounds carrying review threads or failing checks key their
// failure count on HeadSHA alone so base advances do not reset them; pure
// base-sync rounds key on (HeadSHA, BaseSHA).
func countFailure(path, out string, t task.Task) (attempts, error) {
	var a attempts
	existed := false
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &a); err != nil {
			return a, fmt.Errorf("parse %s: %w", path, err)
		}
		existed = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return a, err
	}
	syncBase := ""
	if pureSyncTask(t) {
		syncBase = t.PR.BaseSHA
	}
	if existed && (a.HeadSHA != t.PR.HeadSHA || a.BaseSHA != syncBase) {
		counted := a.Counted
		if res, err := readResult(out, t); err == nil && res.FinishedAt.After(counted) {
			counted = res.FinishedAt
		}
		a = attempts{HeadSHA: t.PR.HeadSHA, BaseSHA: syncBase, Counted: counted}
		return a, writeJSON(path, a)
	}
	if !existed {
		a = attempts{HeadSHA: t.PR.HeadSHA, BaseSHA: syncBase}
	}
	if res, err := readResult(out, t); err == nil && res.Outcome == task.Failed && res.FinishedAt.After(a.Counted) {
		a.Failures++
		a.Counted, a.Reason = res.FinishedAt, res.Reason
	}
	return a, writeJSON(path, a)
}

// resolveTask turns a decision into a task for the worker. The task is
// numbered by the round's place in the pull request's life, so a later round
// never reuses an earlier round's directories. Threads get short IDs the
// agent can answer by.
// teammates are the repo config's reviewers who are people, not teams,
// other than the owner: a thread one of them starts counts once the owner
// or CodeRabbit backs it.
func teammates(cfg repoconfig.Config, owner string) []string {
	var out []string
	for _, r := range cfg.ReviewersBut(owner) {
		if !strings.Contains(r, "/") {
			out = append(out, r)
		}
	}
	return out
}

// roleOf is the role an asker has on the pull request, which the agent
// weighs their word by.
func roleOf(c resolve.Comment, owner string, bots, mates []string) string {
	login := strings.TrimSuffix(c.Author, "[bot]")
	has := func(list []string) bool {
		for _, l := range list {
			if strings.EqualFold(strings.TrimSuffix(l, "[bot]"), login) {
				return true
			}
		}
		return false
	}
	// A person can't pass for a bot, nor a bot for a person, whatever the
	// login says.
	bot := c.AuthorType == "Bot"
	switch {
	case !bot && strings.EqualFold(login, owner):
		return task.RoleOwner
	case bot && has(bots):
		return task.RoleReviewBot
	case !bot && has(mates):
		return task.RoleTeammate
	}
	return task.RoleOther
}

func resolveTask(ac app.Config, cfg repoconfig.Config, pr resolve.PR, d resolve.Decision) task.Task {
	title := pr.Title
	if title == "" && pr.Body == "" {
		title = fmt.Sprintf("PR #%d", pr.Number)
	}
	t := task.Task{
		ID:      fmt.Sprintf("%s-pr%d-r%d", cfg.Name, pr.Number, d.Seq),
		Kind:    task.KindResolve,
		Repo:    cfg.Name,
		BaseRef: pr.BaseRef,
		Ticket: task.Ticket{Source: task.SourceGitHubPR, Key: strings.TrimPrefix(pr.HeadRef, publish.BranchPrefix),
			URL: pr.URL, Title: title, Body: pr.Body},
		Budget: cfg.Budget,
		PR:     &task.PullRequest{Number: pr.Number, HeadRef: pr.HeadRef, HeadSHA: pr.HeadSHA, BaseSHA: d.BaseSHA, Round: d.Seq},
	}
	if cfg := cfg.WithDefaults(); cfg.Validate() == nil {
		t.RepoConfig = cfg
	}
	t.ApplyDefaults()
	mates := teammates(cfg, ac.Owner)
	for i, th := range d.Threads {
		root := th.Root()
		tt := task.Thread{ID: fmt.Sprintf("T%d", i+1), NodeID: th.ID, CommentID: root.DatabaseID, Path: th.Path, Line: th.Line,
			ByBot: root.AuthorType == "Bot", ByCodeRabbit: isCodeRabbitComment(root, ac.ReviewBots), Endorsed: th.Endorsed}
		for _, c := range th.Pending {
			tt.Asks = append(tt.Asks, task.Ask{Author: c.Author, Role: roleOf(c, ac.Owner, ac.ReviewBots, mates), Body: c.Body})
		}
		t.PR.Threads = append(t.PR.Threads, tt)
	}
	for i, c := range d.Checks {
		t.PR.Checks = append(t.PR.Checks, task.Check{ID: fmt.Sprintf("C%d", i+1), Name: c.Name, Summary: cutRunes(c.Summary, maxCheckSummary)})
	}
	for i, c := range d.Comments {
		t.PR.Comments = append(t.PR.Comments, task.PRComment{
			ID:        fmt.Sprintf("P%d", i+1),
			CommentID: c.DatabaseID,
			Author:    c.Author,
			Body:      c.Body,
		})
	}
	fitPRComments(&t)
	fitCheckText(&t, d.Checks)
	return t
}

const (
	// maxCheckSummary bounds what a failing check says of itself, in its task.
	maxCheckSummary = 4000
	// maxCheckText bounds one check run's standard detail text in its task.
	maxCheckText = 64 << 10
)

// queuedItemSampleTimestamp uses the widest RFC3339Nano form so fitCheckText
// budgets against the full indented queue.Item written by queue.Push and Claim.
var queuedItemSampleTimestamp = time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.FixedZone("UTC-7", -7*3600))

func encodedQueueItemSize(t task.Task) (int, error) {
	if t.Issued.IsZero() {
		t.Issued = queuedItemSampleTimestamp
	}
	b, err := queue.EncodeItem(queue.Item{
		Task:     t,
		Enqueued: queuedItemSampleTimestamp,
		Claims:   3,
	})
	if err != nil {
		return 0, err
	}
	return len(b), nil
}

// fitPRComments trims a round's owner-comment batch when the full queue item
// would exceed queue.MaxItem. Standalone-oversized comments are dropped first
// (recording SkippedCommentID so an unanswered oversized comment never blocks
// later normal comments or advances the contiguous watermark past it); normal
// comments then drop highest-CommentID first so omitted trailing comments run
// next round; and a lone remaining oversized comment is marked Truncated so
// publication escalates to the owner without marking it answered.
func fitPRComments(t *task.Task) {
	if t.PR == nil || len(t.PR.Comments) == 0 {
		return
	}
	size, err := encodedQueueItemSize(*t)
	if err != nil || size <= queue.MaxItem {
		return
	}
	const maxContextBody = 24 << 10
	if len([]rune(t.Ticket.Body)) > maxContextBody {
		t.Ticket.Body = cutRunes(t.Ticket.Body, maxContextBody)
		if t.Ticket.Title == "" && t.Ticket.Body == "" {
			t.Ticket.Body = "…"
		}
		size, err = encodedQueueItemSize(*t)
		if err == nil && size <= queue.MaxItem {
			return
		}
	}
	minKeep := 0
	if len(t.PR.Threads) == 0 && len(t.PR.Checks) == 0 {
		minKeep = 1
	}
	finish := func() {
		if t.PR.SkippedCommentID <= 0 {
			return
		}
		var maxKept int64
		for _, c := range t.PR.Comments {
			if c.CommentID > maxKept {
				maxKept = c.CommentID
			}
		}
		if maxKept < t.PR.SkippedCommentID {
			t.PR.SkippedCommentID = 0
		}
	}
	for len(t.PR.Comments) > minKeep {
		oversizedIdx := -1
		for i, c := range t.PR.Comments {
			if standaloneCommentOversized(*t, c) {
				oversizedIdx = i
				break
			}
		}
		if oversizedIdx < 0 {
			break
		}
		cid := t.PR.Comments[oversizedIdx].CommentID
		if cid > 0 && (t.PR.SkippedCommentID == 0 || cid < t.PR.SkippedCommentID) {
			t.PR.SkippedCommentID = cid
		}
		t.PR.Comments = slices.Delete(t.PR.Comments, oversizedIdx, oversizedIdx+1)
		for i := range t.PR.Comments {
			t.PR.Comments[i].ID = fmt.Sprintf("P%d", i+1)
		}
		size, err = encodedQueueItemSize(*t)
		if err == nil && size <= queue.MaxItem {
			finish()
			return
		}
	}
	for len(t.PR.Comments) > minKeep {
		drop := len(t.PR.Comments) - 1
		for i := len(t.PR.Comments) - 2; i >= 0; i-- {
			if t.PR.Comments[i].CommentID > t.PR.Comments[drop].CommentID {
				drop = i
			}
		}
		t.PR.Comments = slices.Delete(t.PR.Comments, drop, drop+1)
		for i := range t.PR.Comments {
			t.PR.Comments[i].ID = fmt.Sprintf("P%d", i+1)
		}
		size, err = encodedQueueItemSize(*t)
		if err == nil && size <= queue.MaxItem {
			finish()
			return
		}
	}
	if len(t.PR.Comments) == 1 {
		if len([]rune(t.Ticket.Body)) > maxCheckSummary {
			t.Ticket.Body = cutRunes(t.Ticket.Body, maxCheckSummary)
			size, err = encodedQueueItemSize(*t)
			if err == nil && size <= queue.MaxItem {
				finish()
				return
			}
		}
		body := strings.TrimSpace(t.PR.Comments[0].Body)
		t.PR.Comments[0].Truncated = true
		t.PR.Comments[0].Body = ""
		emptySize, err := encodedQueueItemSize(*t)
		if err == nil && emptySize < queue.MaxItem {
			avail := queue.MaxItem - emptySize + 2
			fitted := fitJSONString(body, avail, len([]rune(body)))
			if strings.TrimSpace(fitted) == "" && avail >= 5 {
				fitted = "…"
			}
			t.PR.Comments[0].Body = fitted
		}
	}
	finish()
}

func standaloneCommentOversized(t task.Task, c task.PRComment) bool {
	pr := *t.PR
	pr.Comments = []task.PRComment{{ID: "P1", CommentID: c.CommentID, Author: c.Author, Body: c.Body}}
	pr.SkippedCommentID = c.CommentID
	t.PR = &pr
	if len([]rune(t.Ticket.Body)) > maxCheckSummary {
		t.Ticket.Body = cutRunes(t.Ticket.Body, maxCheckSummary)
	}
	sz, err := encodedQueueItemSize(t)
	return err == nil && sz > queue.MaxItem
}

func fitCheckText(t *task.Task, checks []resolve.Check) {
	var order []int
	for i, c := range checks {
		if c.Text != "" {
			order = append(order, i)
		}
	}
	if len(order) == 0 {
		return
	}
	baseSize, err := encodedQueueItemSize(*t)
	if err != nil || baseSize >= queue.MaxItem {
		return
	}
	avail := queue.MaxItem - baseSize
	slices.SortFunc(order, func(a, b int) int {
		return len(checks[a].Text) - len(checks[b].Text)
	})
	const fieldOverhead = len(",\n          \"text\": ")
	for pos, idx := range order {
		rem := len(order) - pos
		share := min(maxCheckText, avail/rem-fieldOverhead)
		if share <= 0 {
			break
		}
		txt := fitJSONStringTail(checks[idx].Text, share, maxCheckText)
		if txt == "" {
			continue
		}
		t.PR.Checks[idx].Text = txt
		nextSize, err := encodedQueueItemSize(*t)
		if err != nil || nextSize > queue.MaxItem {
			t.PR.Checks[idx].Text = ""
			continue
		}
		avail = queue.MaxItem - nextSize
		if avail <= 0 {
			break
		}
	}
}

func fitJSONStringTail(s string, maxJSONBytes, maxRunes int) string {
	if maxJSONBytes <= 2 || maxRunes <= 0 {
		return ""
	}
	cur := tailRunes(s, maxRunes)
	for cur != "" {
		q, err := json.Marshal(cur)
		if err != nil {
			return ""
		}
		if len(q) <= maxJSONBytes {
			return cur
		}
		runes := []rune(cur)
		next := len(runes) * max(maxJSONBytes-2, 1) / len(q)
		if next >= len(runes) {
			next = len(runes) - 1
		}
		if next <= 0 {
			return ""
		}
		candidate := tailRunes(s, next)
		if len([]rune(candidate)) >= len(runes) {
			candidate = string(runes[len(runes)-next:])
		}
		cur = candidate
	}
	return ""
}

func tailRunes(s string, limit int) string {
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	start := len(runes) - limit
	tail := string(runes[start:])
	if runes[start-1] != '\n' {
		if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl+1 < len(tail) {
			return tail[nl+1:]
		}
	}
	return tail
}

func fitJSONString(s string, maxJSONBytes, maxRunes int) string {
	if maxJSONBytes <= 2 || maxRunes <= 0 {
		return ""
	}
	cur := cutRunes(s, maxRunes)
	for cur != "" {
		q, err := json.Marshal(cur)
		if err != nil {
			return ""
		}
		if len(q) <= maxJSONBytes {
			return cur
		}
		runes := []rune(cur)
		next := len(runes) * max(maxJSONBytes-2, 1) / len(q)
		if next >= len(runes) {
			next = len(runes) - 1
		}
		if next <= 0 {
			return ""
		}
		candidate := cutRunes(s, next)
		if len([]rune(candidate)) >= len(runes) {
			candidate = string(runes[:next])
		}
		cur = candidate
	}
	return ""
}

func codeRabbitBot(bots []string) string {
	if bot := resolve.ReviewBotFrom(bots); bot != "" {
		return bot
	}
	return "coderabbitai"
}

func isCodeRabbitComment(c resolve.Comment, bots []string) bool {
	return c.AuthorType == "Bot" &&
		strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(c.Author), "[bot]"), strings.TrimSuffix(codeRabbitBot(bots), "[bot]"))
}

func appendUniqueFlow(dst []string, val string) []string {
	if val == "" || slices.Contains(dst, val) {
		return dst
	}
	return append(dst, val)
}

func observePRReviewTelemetry(recPath string, pr resolve.PR, bots []string, prior PRReviewSeen) (PRReviewObservation, error) {
	tel := resolve.CollectReviewTelemetry(pr, codeRabbitBot(bots))
	if len(tel.ReviewedHeads) == 0 && len(tel.BotThreads) == 0 {
		return PRReviewObservation{}, nil
	}
	rec, err := readPRRecord(recPath)
	if err != nil {
		return PRReviewObservation{}, err
	}
	seenHeads := make(map[string]bool, len(rec.CountedHeads)+len(prior.Heads))
	for _, s := range rec.CountedHeads {
		seenHeads[s] = true
	}
	for _, s := range prior.Heads {
		seenHeads[s] = true
	}
	seenThreads := make(map[string]bool, len(rec.CountedThreads)+len(prior.Threads))
	for _, s := range rec.CountedThreads {
		seenThreads[s] = true
	}
	for _, s := range prior.Threads {
		seenThreads[s] = true
	}
	obs := PRReviewObservation{Telemetry: tel}
	for _, sha := range tel.ReviewedHeads {
		if seenHeads[sha] {
			continue
		}
		seenHeads[sha] = true
		obs.Delta.PRReviews++
		obs.Seen.Heads = append(obs.Seen.Heads, sha)
	}
	for _, th := range tel.BotThreads {
		if seenThreads[th.NodeID] {
			continue
		}
		seenThreads[th.NodeID] = true
		obs.Delta.AddSeverity(th.Severity, 1)
		obs.Seen.Threads = append(obs.Seen.Threads, th.NodeID)
		obs.Threads = append(obs.Threads, th)
	}
	return obs, nil
}

func recordObservedPRTelemetry(recPath string, obs PRReviewObservation) error {
	if recPath == "" || (len(obs.Seen.Heads) == 0 && len(obs.Seen.Threads) == 0) {
		return nil
	}
	rec, err := readPRRecord(recPath)
	if err != nil {
		return err
	}
	changed := false
	for _, sha := range obs.Seen.Heads {
		if next := appendUniqueFlow(rec.CountedHeads, sha); len(next) != len(rec.CountedHeads) {
			rec.CountedHeads = next
			changed = true
		}
	}
	for _, id := range obs.Seen.Threads {
		if next := appendUniqueFlow(rec.CountedThreads, id); len(next) != len(rec.CountedThreads) {
			rec.CountedThreads = next
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return writePRRecord(recPath, rec)
}

func readCountedDispositions(recPath string) (map[string]bool, error) {
	out := map[string]bool{}
	if recPath == "" {
		return out, nil
	}
	rec, err := readPRRecord(recPath)
	if err != nil {
		return nil, err
	}
	for _, k := range rec.CountedDispositions {
		out[k] = true
	}
	return out, nil
}

func recordCountedDispositions(recPath string, keys []string) error {
	if recPath == "" || len(keys) == 0 {
		return nil
	}
	rec, err := readPRRecord(recPath)
	if err != nil {
		return err
	}
	before := len(rec.CountedDispositions)
	for _, k := range keys {
		rec.CountedDispositions = appendUniqueFlow(rec.CountedDispositions, k)
	}
	if len(rec.CountedDispositions) == before {
		return nil
	}
	return writePRRecord(recPath, rec)
}
