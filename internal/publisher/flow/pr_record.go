package flow

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/publisher/resolve"
)

// prRecord is the publisher's own state for one pull request: when the
// resolver first saw its head, when Step 1 marked it ready, whether Step 2
// reviewer handoff completed, when CodeRabbit was asked, a handoff it started
// and hasn't finished, and whether it holds a change waiting on owner review.
type prRecord struct {
	// Account pins the bound GitHub account ID (accounts/<id>.json) that opened
	// or adopted this pull request.
	Account string `json:"account,omitempty"`
	// Origin and FullName record the canonical web origin and OWNER/REPO
	// identity this checkpoint belongs to so legacy checkpoints are never
	// shared across origins or rebound repositories.
	Origin         string    `json:"origin,omitempty"`
	FullName       string    `json:"full_name,omitempty"`
	HeadSHA        string    `json:"head_sha"`
	At             time.Time `json:"at"`
	SeenDraft      bool      `json:"seen_draft,omitempty"`
	ReadyAt        time.Time `json:"ready_at,omitzero"`
	ReadyHandedOff bool      `json:"ready_handed_off,omitempty"`
	AskedAt        time.Time `json:"asked_at,omitzero"`
	VerifyAskedAt  time.Time `json:"verify_asked_at,omitzero"`
	Handoff        string    `json:"handoff,omitempty"`
	// Unreviewed is set once the publisher has pushed a change no
	// CodeRabbit review covers, for good: the pull request holds it.
	Unreviewed bool `json:"unreviewed,omitempty"`
	// Risk is the ticket's normalized triage risk ("low", "medium", "high")
	// recorded when a new pull request is opened so standalone resolve runs
	// can apply risk-gated Ready verify even when RoundOptions.Risk is empty.
	Risk string `json:"risk,omitempty"`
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

func normalizeWebOrigin(web string) string { return task.NormalizePROrigin(web) }

func prFullName(owner, repo string) string { return task.PRFullName(owner, repo) }

func prScopeHash(origin, owner, repo string) string { return task.PRScopeHash(origin, owner, repo) }

func isLowerHex(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return len(s) > 0
}

func parsePRURLIdentity(raw string) (origin, owner, repo string, ok bool) {
	return task.ParsePRURLIdentity(raw)
}

func legacyMatchesPRIdentity(path, origin, fullName string) bool {
	rec, err := readPRRecord(path)
	if err != nil {
		return origin == "https://github.com"
	}
	if rec.Origin != "" || rec.FullName != "" {
		originOK := (rec.Origin == "" && origin == "https://github.com") || (rec.Origin != "" && normalizeWebOrigin(rec.Origin) == origin)
		repoOK := rec.FullName == "" || strings.EqualFold(rec.FullName, fullName)
		return originOK && repoOK
	}
	return origin == "https://github.com"
}

func (d Dirs) prScoped(repoName, origin, owner, repo string, number int) string {
	return filepath.Join(d.Own, "prs", fmt.Sprintf("%s-%s-%d.json", strings.ToLower(repoName), prScopeHash(origin, owner, repo), number))
}

func (d Dirs) prPath(repoName string, number int, web, owner, repo string) string {
	origin := normalizeWebOrigin(web)
	fullName := prFullName(owner, repo)
	if fullName == "" {
		return d.pr(repoName, number)
	}
	scoped := d.prScoped(repoName, origin, owner, repo, number)
	if _, err := os.Lstat(scoped); err == nil {
		return scoped
	}
	legacy := d.pr(repoName, number)
	if _, err := os.Lstat(legacy); err == nil && legacyMatchesPRIdentity(legacy, origin, fullName) {
		return legacy
	}
	return scoped
}

// setPRMeta persists the ticket's triage risk and pinned GitHub account ID on
// the pull request record.
func setPRMeta(path, risk, account string) error {
	return setPRMetaFor(path, risk, account, "", "")
}

func setPRMetaFor(path, risk, account, origin, fullName string) error {
	if risk == "" && account == "" && origin == "" && fullName == "" {
		return nil
	}
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	if r.Account != "" && account != "" && r.Account != account {
		return fmt.Errorf("pull request record is pinned to account %s, not %s", r.Account, account)
	}
	changed := false
	if risk != "" && r.Risk != risk {
		r.Risk = risk
		changed = true
	}
	if account != "" && r.Account == "" {
		r.Account = account
		changed = true
	}
	if origin != "" && r.Origin == "" {
		r.Origin = origin
		changed = true
	}
	if fullName != "" && r.FullName == "" {
		r.FullName = fullName
		changed = true
	}
	if !changed {
		return nil
	}
	return writePRRecord(path, r)
}

func checkPRAccount(path, account string) error {
	if account == "" {
		return nil
	}
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	if r.Account != "" && r.Account != account {
		return fmt.Errorf("pull request record is pinned to account %s, not %s", r.Account, account)
	}
	return nil
}

// PRAccountFor returns the GitHub account ID pinned on the pull request's
// identity-scoped checkpoint (or matching legacy prs/<repo>-<number>.json),
// or "" if none is recorded yet.
func (d Dirs) PRAccountFor(repoName string, number int, web, owner, repo string) (string, error) {
	if repoName == "" || number < 1 {
		return "", nil
	}
	r, err := readPRRecord(d.prPath(repoName, number, web, owner, repo))
	return r.Account, err
}

// PRAccount returns the GitHub account ID pinned on prs/<repo>-<number>.json,
// or on the sole scoped checkpoint for that repository and pull request number
// when no legacy file exists, or "" if none is recorded yet (or multiple scoped
// checkpoints exist).
func (d Dirs) PRAccount(repo string, number int) (string, error) {
	if repo == "" || number < 1 {
		return "", nil
	}
	legacy := d.pr(repo, number)
	if _, err := os.Lstat(legacy); err == nil {
		r, err := readPRRecord(legacy)
		return r.Account, err
	}
	entries, err := os.ReadDir(filepath.Join(d.Own, "prs"))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	prefix := strings.ToLower(repo) + "-"
	suffix := fmt.Sprintf("-%d.json", number)
	match := ""
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		if len(mid) != 12 || !isLowerHex(mid) {
			continue
		}
		if match != "" {
			return "", nil
		}
		match = filepath.Join(d.Own, "prs", name)
	}
	if match == "" {
		return "", nil
	}
	r, err := readPRRecord(match)
	return r.Account, err
}

// setReadyAt records when Step 1 marked the draft pull request ready for review.
func setReadyAt(path string, now time.Time) error {
	r, err := readPRRecord(path)
	if err != nil {
		return err
	}
	r.SeenDraft = false
	r.ReadyAt = now
	return writePRRecord(path, r)
}

// observeDraftTransition tracks whether an open pull request was seen as a
// draft so a subsequent manual Draft -> Ready transition establishes a fresh
// ReadyAt baseline for ready-phase check and review grace windows without
// resetting the baseline for pull requests that were never observed as drafts.
func observeDraftTransition(path string, r prRecord, isDraft bool, now time.Time) (prRecord, error) {
	if isDraft {
		if r.SeenDraft {
			return r, nil
		}
		r.SeenDraft = true
		return r, writePRRecord(path, r)
	}
	if !r.SeenDraft {
		return r, nil
	}
	r.SeenDraft = false
	if !r.ReadyHandedOff {
		r.ReadyAt = now
	}
	return r, writePRRecord(path, r)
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
	return heldAt(d.pr(repo, number))
}

func (d Dirs) heldFor(repoName string, number int, web, owner, repo string) (bool, error) {
	return heldAt(d.prPath(repoName, number, web, owner, repo))
}

func heldAt(path string) (bool, error) {
	r, err := readPRRecord(path)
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
	return computePRReviewObservation(tel, rec, prior), nil
}

func computePRReviewObservation(tel resolve.ReviewTelemetry, rec prRecord, prior PRReviewSeen) PRReviewObservation {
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
	return obs
}

func recordObservedPRTelemetry(recPath string, obs PRReviewObservation) error {
	return recordObservedPRTelemetryFor(recPath, obs, "", "")
}

func recordObservedPRTelemetryFor(recPath string, obs PRReviewObservation, origin, fullName string) error {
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
	rec.Origin = cmp.Or(rec.Origin, origin)
	rec.FullName = cmp.Or(rec.FullName, fullName)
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
