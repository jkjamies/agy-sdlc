---
type: Package
title: resolve package
description: Fetching a pull request's review state, CI checks, and Actions logs, deciding two-step promotion, base syncs, and fix rounds, and collecting deduplicated CodeRabbit PR telemetry.
tags: [resolver, graphql, decision, cap]
resource: internal/publisher/resolve
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-05T17:45:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
  - { by: agent:antigravity, at: 2026-11-16T20:50:00Z }
---

# resolve package

`internal/publisher/resolve` is the decision behind the [resolve](/workflows/resolve.md)
command. It keeps no state of its own: what it needs is on the pull request,
except when the publisher first saw its head, conflict settle timestamps, and
base-sync watermarks, which come in the `Policy`.

## Fetch

`Fetch(ctx, api, owner, repo, number, capLabel)` reads, in one GraphQL query:

| What | How much | Why |
|---|---|---|
| state, author, branches, head and live base commits (`headRefOid`, `baseRef.target.oid`), `reviewDecision`, fork flag, title, body, URL | — | the gates, base-sync triggers, and the resolve task (*Why `baseRef.target.oid`:* `PullRequest.baseRefOid` stays frozen on conflicting pull requests and lags `refs/heads/<base>`, whereas `baseRef.target.oid` reads the live tip of the target branch and leaves `BaseSHA` empty if the target branch was deleted) |
| `mergeable` and `mergeStateStatus` | — | a conflict with the base, or a branch GitHub marks behind |
| labels | first 50 | whether the cap label is on |
| label events | last 50 | when the cap label was last added |
| reviews | last 100 | the owner's latest review |
| commits, with author and commit dates | last 100 | the rounds (`authoredDate`) and non-`Agy-Sync:` owner pushes (`committedDate`) |
| comments on the pull request | `first: 100` paginated up to 20 pages (2,000 comments) with 64-bit `fullDatabaseId`, `totalCount`, `lastEditedAt`, and first 20 `reactions` (`createdAt`, `user.login`) | earlier handoffs, `/sync` requests, top-level owner conversation comments, and owner reaction timestamps. More than 2,000 fetches the trailing `last: 100` window (`CommentsTailFromID`) and marks `CommentsTruncated` |
| review threads | first 100, with `totalCount` | the work. More than 100 marks the pull request truncated (`ThreadsTruncated`) |
| comments per thread | the first (with up to 20 `reactions` carrying `createdAt` and `user.login`), and the last 30 (with `lastEditedAt`) | who started it, owner endorsements, and who has the last word |

`FetchChecks(ctx, api, owner, repo, number, head)` reads the head's checks
in a query of its own: the first 100 of its `statusCheckRollup`, of the
very commit `Fetch` read the pull request at, by its SHA, so the two agree
though the branch moves between them. It reads each check run's name,
state, title, summary, standard detail `text`, link and App, and each commit status's context,
state, description, link and creator without fetching Actions job logs during
routine PR polls. When callers plan a fix round, exported
`HydrateCheckLogs(ctx, api, owner, repo, checks)` (when `api` implements the
optional `JobLogs` interface `JobLogTail`, satisfied by
[githubapp](/modules/githubapp.md)) hydrates up to `maxChecksARound` (10)
failed check runs within a shared 30-second hydration budget
(`maxJobLogHydrate`) whose `Text` is empty or only a generic exit-code line and
whose `detailsUrl` matches a GitHub Actions job in the same `owner/repo`
(`^https://github\.com/([^/]+)/([^/]+)/actions/runs/[0-9]+/job/([0-9]+)(?:\?[^#]*)?$`;
legacy `/actions/runs/<id>` URLs lack a job ID and remain unsupported),
redacting credential lines with `secretscan.RedactLines` ([secretscan](/modules/secretscan.md)) before
storing the bounded 64 KiB log tail in `Check.Text` and falling back cleanly
to the GraphQL `Summary` (preserving all already-read GraphQL checks) on
`403`/`404`, shared hydration budget exhaustion, per-request HTTP timeouts
while the parent context remains active, or other non-parent-context errors so
missing `Actions: Read-only` permission or slow log fetches never block round
planning. Each becomes a
`Check` that is running, failed or done. A check run's `Summary` is its title
and summary, then its first 10 annotations, each as
`<level> <path>:<line>: <message>`, while `Text` carries trimmed standard
`CheckRun.text` or the hydrated Actions job log tail when available:

| GitHub says | `Check.State` |
|---|---|
| a check run not yet completed; a status pending, or expected and not yet reported | running |
| a check run that failed, timed out, failed to start or wants an action; a status that failed or errored | failed |
| anything else: passed, neutral, skipped or cancelled | done |

It is apart from `Fetch` since it takes permissions an App made before it
lacks, which GitHub refuses with `FORBIDDEN`. A head with more than 100
checks gives `ErrChecksUnread`. Either way, the publisher decides as if
there were none. A head that isn't there is an error, and the pass reads
it again.

## Decide

`Decide(pr, policy)` returns a `Decision`:

- `Act`, with `Round` (counted since the owner's last review or unedited
  top-level conversation comment), `Seq`
  (monotonic over the pull request's life across persisted `Policy.RoundSeq`
  and `Agy-Round:` / `Agy-Sync:` commit trailers), any pending `Threads`,
  `Checks`, and `Comments` (unedited top-level owner conversation comments),
  and optional `BaseSHA`,
  `SyncCommentID` and `ApprovedAt` when the round merges and harmonizes
  `BaseRef`;
- or `Cap`, to hand off;
- or neither, with a reason;
- plus `OwnerActivityAt`, the newest non-agent owner review, pull-request
  comment or thread comment timestamp on `pr`, so the
  [orchestrator](/workflows/orchestrate.md) resets active ticket spend counters
  whenever the owner engages on an open pull request.

The order:

1. **Gates.** The pull request must be open, the agent's, not from a fork,
   and on an allowed branch. The agent's (`agentPR`) is one the owner's
   account, a `User`, opened, with `AgentMarker` in its description, or one
   `Policy.Adopted` marks as adopted by the owner. An allowed branch
   (`allowedBranch`) starts with `BranchPrefix` or, when `Policy.Adopted` is
   set, matches `Policy.AllowedBranch`, and is never `main`, `master` or the
   pull request's base branch. `HasLabel(labels, label)` checks whether a
   pull request carries a label, without regard to case.
2. **Waiting.** If the cap label is on and the owner hasn't reviewed or posted
   a still-qualifying unedited non-agent top-level conversation comment
   (`liveOwnerReview`, without trusting cached `Policy.OwnerReviewAt`, which is
   persisted only when a round or action proceeds and used for round-count
   resets via `lastOwnerReview`) since it was added, stop.
3. **Truncation.** If there are more threads (`ThreadsTruncated`) than were
   read, or `CommentsTruncated` is set without `Policy.OwnerCommentID` covering
   `CommentsTailFromID`, hand off.
4. **Threads, failing checks, and top-level owner comments.** Keep unresolved
   threads that count and still have something pending, up to 10 failing checks
   of `PR.Checks` not yet answered on the head, and any pending unedited
   top-level owner conversation comments (`pendingOwnerComments`, up to 10 per
   round: authored by the owner as a `User` without `AgentMarker`, non-empty,
   not a `/sync` command, single-line `@coderabbitai` command, or short casual
   acknowledgment such as `"LGTM"`, `"thanks! 🚀"`, or `"👍"`,
   `!Edited && updatedAt == createdAt`, with a positive
   `DatabaseID > Policy.OwnerCommentID`, not listed in
   `Policy.AnsweredCommentIDs`, and no unedited agent reply (`!Edited &&
   updatedAt == createdAt`) carrying `Policy.CommentMarker(DatabaseID)` on its
   own header line before `AgentMarker`). A thread counts when one of `Reviewers` started it (unless it is a bot-authored reviewer thread skipped by `skipBotThread` because it is explicitly tagged below `Policy.MinBotSeverity`—untagged bot threads are preserved—or opens with a non-critical speculative `Question:` probe, with no owner `👍`/`❤️` reaction or non-agent reply endorsing it),
   or when `endorsement` says how it was backed, which it records in
   `Thread.Endorsed`:
   - the owner reacted to its first comment with 👍 (`THUMBS_UP`) or ❤️
     (`HEART`);
   - the owner replied in it, a comment of theirs that isn't the agent's;
   - CodeRabbit, the `ReviewBot`, replied in it, when one of `Teammates`
     started it.

   Then:
   - Before the agent's first reply, any comment from `Reviewers` is pending,
     and in a backed thread so are its starter's.
   - After a reply, only comments from `FollowUps` are, which is the owner
     alone.
   - Logins match the way GitHub reports them: REST says `name[bot]` where
     GraphQL says `name`.
5. **Conflict settle window (`Mergeable == "CONFLICTING"`).** If `BaseSHA` is
   missing or equals `HeadSHA`, wait for GitHub's base ref state; if `BaseSHA`
   already matches `Policy.SyncedBase` (from `synced_head` or because
   `publish.Behind` confirmed `HeadSHA` already contains `BaseSHA`), wait for
   GitHub's mergeability state to catch up; if bundled pending `Threads`,
   `Checks`, or `Comments` reach `MaxRounds`, hand off. Otherwise wait until `ConflictCooldown` (10 minutes by default) has
   passed since `ConflictBaseSeen` or `ConflictCap` (30 minutes by default) has
   passed since `ConflictFirstSeen` (unless `Policy.ForceSync` or an unedited
   owner `/sync` comment bypasses the wait), then plan a round with
   `Decision.BaseSHA = pr.BaseSHA`, bundling any pending `Threads`, `Checks`,
   and `Comments` into the same task.
6. **Behind-base lifecycle gates (`pr.Behind || pr.MergeState == "BEHIND"`).**
   When not conflicting, `BaseSHA` (`!= HeadSHA` and `!= Policy.SyncedBase`)
   starts or joins a round only at discrete gates:
   - **Gate B (piggybacked on active fix rounds):** when pending `Threads`,
     `Checks`, or `Comments` already start a round, `Decision.BaseSHA = pr.BaseSHA` merges and
     harmonizes `BaseRef` in that same round when `Mergeable != "UNKNOWN"`.
   - **Explicit owner sync:** when `Policy.ForceSync` is set (`--sync`) or the
     owner posted a new, unedited `/sync` comment (`!c.CreatedAt.IsZero() &&
     c.UpdatedAt.Equal(c.CreatedAt)`) on the pull request after
     `Policy.SyncCommentID` (`Decision.SyncCommentID`, trusting `SyncCommentID`
     whenever `Policy.SyncRecorded`, `SyncCommentID > 0` or `SyncedBase != ""`
     holds recorded sync state and falling back to the latest `Agy-Sync:` commit
     timestamp only when no sync state is recorded, so `/sync` requests posted
     between sync planning and commit creation or during a fix round remain
     eligible), `Decision.BaseSHA = pr.BaseSHA` starts a sync round when the pull
     request is behind `BaseRef` with a known mergeable `BaseSHA`.
   - **Gate A (before Draft → Ready Step 1):** when a draft has settled its
     running checks (or `CheckGrace` elapsed) and would set
     `Decision.MarkReady`, if behind base and `!Policy.DraftSynced`, it waits
     if `pr.BaseSHA` is missing or `pr.Mergeable` is `UNKNOWN`, and otherwise
     plans a base-sync round (`Decision.BaseSHA = pr.BaseSHA`,
     `Decision.DraftSync = true`, `Decision.Unlabel` when an owner review
     lifted the cap label) while still Draft instead of marking stale code
     ready.
   - **Gate C (`APPROVED`):** on a non-draft pull request with nothing else to
     fix, once the pull request is approved (`pr.ReviewDecision == "APPROVED"`
     or a latest non-dismissed human `APPROVED` review with no active
     `CHANGES_REQUESTED` or `REVIEW_REQUIRED`) and behind base (when
     `Policy.ApprovedSyncAt` has not already synced after that approval, or
     `Policy.RequiresCurrent` needs the branch current once running checks
     finish), it plans one final base-sync round (`Decision.BaseSHA =
     pr.BaseSHA`, `Decision.ApprovedAt`). While waiting for human review without
     approval, behind-base pull requests stay quiet.
7. **The cap.** Count commits with an `Agy-Round:` trailer authored after the
   owner's last review (`SyncTrailer`, `Agy-Sync:`, advances `Seq` over the pull
   request's life without counting toward `MaxRounds`). When pending `Threads`,
   `Checks`, or `Comments` triggered the round and `Agy-Round:` commits reach `MaxRounds`,
   hand off, unless the agent already posted a handoff (found by
   `HandoffMarker`) after both that review and the last round; pure upstream
   base syncs (`len(Threads) == 0 && len(Checks) == 0 && len(Comments) == 0 && BaseSHA != ""`) are
   not capped by `MaxRounds`.
8. **Act.** Otherwise act, with `Unlabel` set when the owner's review lifted
   the cap label.

The tests pin each rule, including two cases an independent review found: a bot's
acknowledgement reopening a thread, and a rebase making old rounds count
again.

**Draft and Ready lifecycle.** Promotion is split into two steps
([resolve](/workflows/resolve.md)):
- **Step 1 (`Decision.MarkReady` on Draft):** when a draft has nothing to fix,
  is neither `WasReady` nor `Held`, its counted `PR.Checks` have settled (or
  `CheckGrace` elapsed from `HeadSeen`), and any Gate A `DraftSync` is clean or
  already done (`DraftSynced`), `Decide` returns `Decision.MarkReady` with zero
  CodeRabbit asks while Draft.
- **Ready asks (`Decision.Ask` / `Decision.AskVerify` on Ready):** on a Ready
  pull request with nothing to fix, `ask` skips `Policy.CleanMerge` heads and
  empty `Policy.ReviewBot`. With `AskReview`, an unreviewed Ready head gets
  `Decision.Ask` until the agent's request tagged `AskMarker` is on the pull
  request or recorded in `AskedAt` (including on follow-up unreviewed Ready fix
  heads after `ReadyHandedOff`). With `AskVerify`, a Ready pull request gets
  `Decision.AskVerify` at most **once per pull request** prior to Step 2
  handoff (`!handedOff`) when `Policy.Risk` is `"medium"` or `"high"` (skipping
  `"low"` and `""`), until `VerifyAskedAt` (persisted across head changes) or
  any prior agent comment (owner + `AgentMarker`) carrying `VerifyMarkerPrefix`
  (`<!-- agy-sdlc:verify-asked `) or `VerifyMarker` is present—allowing
  one-time Verify on the first Ready head even after Draft CI-fix (`Agy-Round:`)
  or Gate A draft sync (`Agy-Sync:`) commits while never blocking Step 2
  handoff.
- **Step 2 (`Decision.HandOffReview` with `Note` on Ready):** once a Ready pull
  request is not yet handed off (`!Policy.ReadyHandedOff` and no prior agent
  comment matching `ReadyMarkerPrefix` / `ReadyMarker`), has CodeRabbit review
  coverage (or `Grace` elapsed from `max(HeadSeen, ReadyAt, askedAt)`,
  `Policy.CleanMerge`, `Policy.ReviewBot == ""`, or `!Policy.AskReview` under
  `coderabbit_off` / `coderabbit_pr_off`), and counted running checks have settled (or `CheckGrace`
  elapsed from `max(HeadSeen, ReadyAt)`), `Decide` returns
  `Decision.HandOffReview` with `Note`.
- **Who it waits for:** `Policy.ReviewBot`, which `ReviewBotFrom(bots)` sets
  to `CodeRabbit` when it is among the configured review bots, wherever it
  is listed. Only a bot's own reviews and comments count (`AuthorType`), and
  its summary is its first comment that starts with the summary marker.
- **What counts as its review:** a review of the head, or the head as the
  newest commit in the summary's recent-review section, once it has stood
  for `Settle`. Its rate-limit notice names commits too, so the rest of the
  summary is never read for one.
- **How long:** `HeadSeen`, `ReadyAt`, `AskedAt`, `Grace`, `CheckGrace` and
  `Now`. A zero `HeadSeen`, or one after `Now`, waits.
- **Failing checks:** one of `PR.Checks` that failed and counts acts as a
  thread does, in `Decision.Checks`, beside any threads, the first 10 of
  them. One the agent answered on the head isn't taken up again: one named
  in `AnsweredChecks`, the publisher's record, or one whose `CheckMarker`
  is in a comment of the agent's.
- **The agent's own comments** (`byAgent`) are comments by the owner's
  account, a `User`, that carry `AgentMarker`: its replies, handoffs, ready
  notes and requests. Anyone can type the marker, so it counts only from
  the owner's account, and the owner's comments without it are the owner's.
- **The agent's replies aren't the owner's reviews** (`agentReview`). GitHub
  files each reply in a thread as a review by its author, the owner. A
  review whose comments all carry the marker, and whose body is empty or
  carries it too, is the agent's, so it neither restarts the round count
  nor lifts the label. The fetch reads up to 20 comments of each review,
  and one with more is the owner's.
- **Held:** with `Held`, the pull request holds a change waiting on owner
  review, so a draft never gets `Decision.MarkReady` and never asks CodeRabbit
  while Draft: it waits for the owner to make it ready.
- **Unfinished handoffs:** `Unfinished(pr, policy)` says whether a handoff
  the publisher recorded is still to finish: open, labeled, no owner review
  since the label, and no handoff comment from the agent since.
- **What the fetch adds:** the node ID and draft state; `WasReady`, from the
  pull request's ready-for-review and convert-to-draft events (the
  connection's counts ignore its type filter, so the nodes say); the commit
  each review was of; who wrote the pull request, each review and each
  comment, and whether as a `User` or a `Bot`; the description; each
  review's body and comments; and the reactions on each thread's first
  comment, 20 at most.

The tests read CodeRabbit's real summaries, trimmed and with their IDs
zeroed, from `testdata/`.

## Review telemetry and answer helpers

- **`CollectReviewTelemetry(pr, reviewBot)`** (`review.go`) returns
  `ReviewTelemetry` (reviewed head SHAs and deduplicated `BotThread` entries
  with normalized severities) so [flow](/modules/flow.md) and
  [orchestrate](/workflows/orchestrate.md) fold GitHub CodeRabbit PR reviews
  into `store.Record` without retaining untrusted comment text.
- **`ParseBotSeverity(body)`** runs a linear-time scan over the first two
  non-empty lines of a bot root comment to extract CodeRabbit emoji/markdown
  severity headers normalized to `critical`, `major`, `minor`, or `nitpick`.
- **`HeadReviewed(pr, policy)`**, **`ChecksAnswered(pr, policy)`**, and
  **`CommentsAnswered(pr, policy)`** inspect unedited agent comments carrying
  `AskMarker`, `CheckMarker`, and `CommentMarker` headers before `AgentMarker`
  so [flow](/modules/flow.md) and [publish](/workflows/publish.md) remain
  idempotent across crashes and retries.
- **`EvaluateHumanReview(pr, policy, decision)`** (`human_review.go`) computes
  structured `HumanReview` progress (`Status`: `draft`, `changes_requested`,
  `ready_to_merge`, `unbacked_threads`, `new_comment`, or `waiting_for_review`;
  `UnbackedThreads`/`UnbackedThreadIDs`, `Approved`/`ReadyToMerge`/`ApprovedAt`,
  `ChangesRequestedAt`, `LatestFeedbackAt`/`LatestCommentID`, and
  `OwnerActivityAt`) without retaining raw untrusted comment bodies: it filters
  strictly to non-owner `AuthorType == "User"` accounts excluding bots and
  `Policy.Reviewers` (applied to `approvalTime` as well so configured review
  bots on `User` accounts cannot satisfy approval evidence while preserving
  `ReviewDecision` vetoes and approvals), ignores empty-body `COMMENTED`
  inline-reply wrappers, collects new human replies after agent replies or
  endorsements (and in non-human threads) for feedback tracking without
  counting those threads as unbacked, tracks owner activity across reviews,
  comments, top-level/thread-root `Reaction.CreatedAt`, and non-`Agy-Sync:`
  `Commit.CommittedAt` pushes, and requires non-Draft, `approvalTime`,
  non-`CONFLICTING`/`UNKNOWN` mergeability, `!Decision.Act && !Decision.Cap`,
  and zero running/failing counted checks for `ReadyToMerge` (degrading cleanly
  when `PR.Checks` is empty).
