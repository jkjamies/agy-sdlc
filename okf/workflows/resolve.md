---
type: Workflow
title: resolve
description: How pull requests advance through two-step Draft→Ready→Reviewer Handoff promotion and turn review threads, failing CI checks, top-level owner comments, and base-branch syncs into planned fix rounds or handoffs.
tags: [resolver, review, fix-rounds, cap]
resource: internal/publisher/flow
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
  - { by: agent:antigravity, at: 2026-11-16T20:50:00Z }
---

# resolve

```sh
agy-worker resolve --repo NAME --pr N [--sync] [--orchestrator FILE]
                   [--app FILE] [--state DIR] [--outputs DIR] [--work DIR]
                   [--owner-login LOGIN]
agy-worker run --task <state>/tasks/<repo>-<hash>-pr<N>-r<seq>.json       # as the worker's user
agy-worker publish --task <state>/tasks/<repo>-<hash>-pr<N>-r<seq>.json   # as the publisher's
```

(`--repo` accepts either the configured repo name or `OWNER/REPO`. Exit codes:
`0` when a round is planned or nothing is due, `2` when handed off to the
owner, `1` on error.)

`resolve` plans one fix round; it never runs the agent. The
[orchestrator](/workflows/orchestrate.md) plans rounds the same way, through
[flow](/modules/flow.md), and queues them for the worker. It needs the
owner's GitHub login to read the pull request and to hand it off, and the
agent must run as a user that can't read that login. So the round itself is
the two commands after it.

## What it does

1. **Locks the pull request.** One resolver at a time per pull request.
2. **Reads the pull request** as the owner, using one GraphQL query
   ([resolve package](/modules/resolve.md)): the head and live base commit SHAs
   (`headRefOid` and `baseRef.target.oid`), `reviewDecision`, the labels, when the cap
   label was last added, whether it has been ready for review before, the
   reviews, the commits, the top-level comments (paginated up to 20 pages of
   100 comments plus a trailing `last: 100` window when needed) and the review threads; then, in a
   query of their own, the head's checks (reading standard GraphQL
   `CheckRun.text` alongside title, summary and annotations, and hydrating a
   bounded 64 KiB credential-scrubbed log tail from GitHub Actions—sharing a
   `30s` deadline across up to `10` failed same-repo jobs and breaking
   immediately on HTTP `403`—for failed
   same-repo jobs whose `Text` is empty or only a generic exit-code line,
   falling back cleanly to the GraphQL summary on `403`/`404` when `Actions:
   Read-only` is absent), and via GitHub's compare API whether
   the head is behind the base branch (`publish.Behind`). It records when it
   first saw the head commit, any conflict settle timestamps, and its base-sync
   watermarks in its own state (`prs/<repo>-<N>.json`). A handoff it started
   there and didn't finish is finished first.
3. **Decides,** as below.
4. **Plans the round, if there is one:**
   - **The task:** a resolve task with ID `<repo>-<hash>-pr<N>-r<seq>`
     (scoped by canonical web origin and `owner/repo` via
     `task.RoundTaskID` so rebound aliases and distinct origins never share task
     files, failure attempts, worker outputs, or publish markers), where `seq`
     numbers the round monotonically over the pull request's whole life (persisted
     in `prs/<repo>-<N>.json` as `round_seq` alongside `Agy-Round:` and
     `Agy-Sync:` commit trailers so earlier trailered commits scrolling out of
     `commits(last:100)` or answer-only rounds never repeat an ID), so a later
     round never reuses an earlier one's directories (fitting complete owner-comment
     bodies in ascending `CommentID` order—dropping standalone-oversized comments
     first when other owner comments are present and recording `pr.skipped_comment_id`
     so later comments are delivered without advancing `owner_comment_id` past the
     skipped comment, and marking a single comment `truncated` only when it is the
     sole comment and exceeds `queue.MaxItem` on its own—plus check payloads
     shortest-first against `queue.EncodeItem` within `queue.MaxItem`, `256 KiB`,
     while keeping `Summary` ahead of `Text`). When the round syncs the base branch, `pr.base_sha` binds the
     round to `(head_sha, base_sha)`. The same incomplete round planned again on
     the same head, as after a failure or handoff that pushed nothing, keeps its
     ID (`round_seq_head`). Each planning is issued as a
     run of its own, so publishing tells the runs apart ([task](/modules/task.md)).
   - **Failures:** if this round has already failed 3 times on the same head
     commit (or on the same `(head_sha, base_sha)` pair for a pure base sync with
     no review threads or failing checks; thread- and check-fix rounds always
     count by `HeadSHA` alone, regardless of `BaseSHA` changes), the pull request
     is handed off instead. A failure leaves nothing on GitHub, so without that
     limit the same failing round would run on every trigger.
   - **The label:** comes off if the owner's review just lifted it.
   - **The file:** the task is written to `<state>/tasks/`, and the command
     prints the two commands that finish the round.

## The decision

```mermaid
flowchart TD
    START["resolve.Decide(pr, policy)"]
    OPEN{"Open, same-repo,<br/>agent-opened or adopted?"}
    CAP{"needs-human label on?"}
    LIFT{"Live unedited owner<br/>review or PR comment<br/>after CapLabeledAt?"}
    TRUNC{"Threads > 100 OR<br/>CommentsTruncated past<br/>OwnerCommentID?"}
    CONF{"CONFLICTING?"}
    WORK{"Pending hasWork?<br/>(threads / CI checks /<br/>top-level owner comments)"}
    DRAFT{"PR is Draft?"}
    DSTEP{"Checks settled (1h)<br/>+ !Held & !WasReady?"}
    GATEA{"Behind base &<br/>!DraftSynced (Gate A)?"}
    MARK["Step 1: MarkReady<br/>(checkpoint ReadyAt first;<br/>no CodeRabbit or reviewers yet)"]
    ASK{"Ready & due?<br/>review (!CleanMerge & !CodeRabbitOff)<br/>and/or verify (coderabbit_verify + medium/high)"}
    POSTASK["Post due comment(s) separately:<br/>@coderabbitai review (when review due)<br/>@coderabbitai verify (once/PR when verify due)"]
    RSTEP{"!ReadyHandedOff &<br/>Ready checks + review<br/>(or 30m grace) settled?"}
    HANDOFF["Step 2: HandOffReview<br/>RequestReview + ReadyNote<br/>+ owner notification"]
    SYNC{"Gate C (APPROVED) or<br/>/sync / --sync behind base?"}
    ACT["Plan Resolve Task<br/>(Gate B bundles BaseSHA if behind)<br/>cap check: max_rounds (5) / 3 failures"]
    HO["Handoff (needs-human)"]
    WAIT["Wait (Unlabel if owner lifted cap)"]

    START --> OPEN
    OPEN -->|no| WAIT
    OPEN -->|yes| CAP
    CAP -->|yes| LIFT
    LIFT -->|no| WAIT
    LIFT -->|"yes (Unlabel + reset failures)"| TRUNC
    CAP -->|no| TRUNC
    TRUNC -->|yes| HO
    TRUNC -->|no| CONF
    CONF -->|"yes & hasWork & rounds >= max"| HO
    CONF -->|"yes & settled (10m/30m) or /sync"| ACT
    CONF -->|"yes & settling"| WAIT
    CONF -->|no| WORK
    WORK -->|"yes & rounds >= max"| HO
    WORK -->|"yes & under cap"| ACT
    WORK -->|no| DRAFT
    DRAFT -->|"yes & /sync"| ACT
    DRAFT -->|yes| DSTEP
    DSTEP -->|no| WAIT
    DSTEP -->|yes| GATEA
    GATEA -->|yes| ACT
    GATEA -->|no| MARK
    DRAFT -->|no (Ready)| ASK
    ASK -->|yes| POSTASK
    ASK -->|no| RSTEP
    RSTEP -->|yes| HANDOFF
    RSTEP -->|no| SYNC
    SYNC -->|yes| ACT
    SYNC -->|no| WAIT
```

**Which pull requests:** open, from a branch in the same repo, and either:
- opened by the agent: on an `agy/` branch, by the owner's account, with the
  agent's marker in the description ([publish](/workflows/publish.md));
- or adopted by the owner ([orchestrate](/workflows/orchestrate.md)): recorded
  as adopted in the publisher's pull request state with its allowed head
  branch, opened by the owner's account, and on that branch (never `main`,
  `master` or the pull request's base branch).

Anything else is left alone, the owner's other pull requests and any a bot
opened among them.

**When it waits:** while the cap label is on and the owner hasn't left **live**
unedited evidence (`liveOwnerReview > CapLabeledAt`, never relying on persisted
`OwnerReviewAt` alone—a new GitHub review or an unedited top-level conversation
comment other than `/sync` or a single-line `@coderabbitai` command)
since it was added, nothing runs. "Run nothing more on it" means exactly that:
no fix round runs and no `@coderabbitai review` or `@coderabbitai verify`
comment is posted while waiting for a person (including on held drafts). When
the owner lifts `needs-human` with a bare review or comment and no new work is
due, `Decision.Unlabel` still strips the label across `Wait`, `Ask`,
`MarkReady`, and `HandOffReview` (and resets `attempts.Failures = 0` before
checking the 3-failure cap on `Act`).

**Manual Draft → Ready transitions (`observeDraftTransition`):** `prRecord`
tracks `SeenDraft`. If the owner manually converts a Draft PR (such as a held
draft) to Ready on GitHub while `!ReadyHandedOff`, `observeDraftTransition`
stamps `ReadyAt = now` so Ready-phase `reviewGrace` (`30m`) and `checkGrace`
(`1h`) start fresh rather than expiring immediately from an old `HeadSeen`.

**A held draft stays one.** A pull request the publisher pushed a change to
that no CodeRabbit review covers, that carries bypassed blocking local CLI
findings, or that modified review-held paths (`instruction_files`, `.agents/`,
`**/CODEOWNERS`, `.coderabbit.yaml`/`.yml`) holds it for good, by the publisher's own
record ([publish](/workflows/publish.md)). Then the resolver never makes it
ready, whatever CodeRabbit says or however long it waits, and no handoff
readies it: the owner does, once they have looked. Fix rounds still run on
it after their review or top-level conversation comment, as on any other.

**Two-step Draft → Ready lifecycle with Ready-phase CodeRabbit review and
reviewer handoff.** A new pull request opens as a draft
([publish](/workflows/publish.md)). While it is a draft, `agy-sdlc` spends zero
CodeRabbit PR usage—never posting `@coderabbitai review` or `@coderabbitai
verify` and never waiting on CodeRabbit review:
- **Draft phase (Step 1 — Mark Ready without requesting configured `reviewers`):**
  - **Threads and failing checks:** unresolved threads, failing counted checks,
    and unedited top-level owner comments start fix rounds while still Draft.
  - **Running checks:** a draft waits up to `CheckGrace` (1 hour from
    `HeadSeen`) for counted running checks (`PR.Checks`, excluding
    `ignore_checks` and CodeRabbit's own check runs/statuses).
  - **Gate A base sync:** once Draft checks settle, if behind `base_ref` and
    `draft_synced` is false, it runs one base-sync round while still Draft
    (spending no CodeRabbit review).
  - **Made a draft again or held:** a draft that has been ready before
    (`WasReady`) or is `Held` stays a draft until the owner marks it ready.
  - **Explicit `/sync` on Draft:** when a Draft has no pending work, an owner
    `/sync` comment or `--sync` triggers a sync immediately even before
    `CheckGrace` / Gate A, and even when `Held` or `WasReady`.
  - **Step 1 (`MarkReady`):** once checks settle (or `CheckGrace` expires, naming
    still-running checks in the reason), Gate A is clean/done, and
    the draft is neither `Held` nor `WasReady`, `agy-sdlc` checkpoints `ready_at`
    in `prs/<repo>-<N>.json` **before** calling `publish.MarkReady` (so a crash
    immediately after the GraphQL mutation never loses `ReadyAt`) and transitions
    the pull request from Draft to **Ready for Review** *without* requesting the repo's
    configured `reviewers`, posting a ready note, or sending the owner ready
    notification yet. (This deferral applies to `agy-sdlc`'s own reviewer
    requests and notifications; if the target repository's base branch defines
    `CODEOWNERS`, GitHub itself automatically requests reviews from matching
    code owners when a draft becomes Ready for Review.)
- **Ready phase (CodeRabbit Review + risk-gated Verify):** once a pull request
  is Ready (including newly promoted PRs, no-draft repos, and `adopt`ed Ready
  PRs):
  - **Review (`@coderabbitai review`):** unless `coderabbit_off` is set,
    `coderabbitai[bot]` is absent from `review_bots`, the head already has
    positive CodeRabbit review evidence (for example, if a target repository
    left CodeRabbit draft auto-reviews on), or the head is a verified clean
    3-way merge of an already-reviewed Ready head (`clean_merge_head`), the
    agent posts `@coderabbitai review` once per unreviewed Ready head (in the
    owner's name, tagged with `AskMarker` and `AgentMarker`, persisting
    `asked_at` in `prs/<repo>-<N>.json`) and waits for positive review evidence:
    - a review of that exact commit, which paid plans post;
    - or that exact commit as the newest commit in the recent-review section of
      CodeRabbit's summary comment once the summary has stood for 2 minutes
      (`Settle`), so its review threads have landed.

    A summary that doesn't name the head, a rate-limit notice, or a stale
    pre-ask draft skip summary is no review. Target repositories are expected to
    configure CodeRabbit-side `auto_review` and Verify settings manually (with
    draft auto-reviews typically off): whenever `auto_review` (or a repository
    that left draft auto-reviews enabled) has already left positive review
    evidence on that head, `agy-sdlc` recognizes existing coverage and skips
    posting `@coderabbitai review` (and CodeRabbit deduplicates redundant
    requests for an already-reviewed head), while manual `@coderabbitai review`
    comments still trigger reviews on later unreviewed heads regardless of
    automatic-review settings. After Step 2 handoff has
    already completed (`ready_handed_off`), any later Ready fix round that
    pushes a new unreviewed non-clean-merge commit still posts `@coderabbitai
    review` once unless `coderabbit_off` is set.
  - **Verify (`@coderabbitai verify`):** independently, when `coderabbit_verify`
    is enabled for the repo (opt-in, default off), `coderabbitai[bot]` is in
    `review_bots`, `!CleanMerge`, **and** the ticket's normalized triage risk
    (`cmp.Or(opts.Risk, rec.Risk)`, threaded from `store.Record.Risk` via
    `RoundOptions.Risk` or persisted in `prRecord.Risk` by `flow.Publish` so
    standalone `agy-worker resolve` retains it) is **`medium` or `high`**
    (skipping `low`-risk tickets and untriaged / `adopt`ed PRs with risk `""`),
    the Ready ask path posts `@coderabbitai verify` (tagged with `VerifyMarker`
    and `AgentMarker`) at most **once per pull request** prior to Step 2
    handoff (including when the first Ready head carries an `Agy-Round:` or
    `Agy-Sync:` trailer from a Draft CI-fix or Gate A draft sync), as its own
    separate comment whenever both review and verify are due. It persists
    `verify_asked_at` across head changes in `prs/<repo>-<N>.json` (and
    recognizes any prior owner + `AgentMarker` `<!-- agy-sdlc:verify-asked `
    comment across heads and `ready_handed_off`) so follow-up Ready fix/sync
    rounds never automatically re-trigger `@coderabbitai verify` (developers can
    comment `@coderabbitai verify` manually when warranted). `coderabbit_verify`
    is strictly PR-comment-only (the worker never invokes `coderabbit verify`
    locally), CodeRabbit-side Verify setup remains manual per project, and
    Verify never blocks Step 2 reviewer handoff (`coderabbitai[bot]` check runs
    and statuses remain excluded from counted checks).
  - **No review in time / `coderabbit_off`:** when `coderabbit_off` is set (or
    `coderabbitai[bot]` is absent from `review_bots`), Step 2 does not wait on
    CodeRabbit review. Otherwise, if no review of the Ready head arrives within
    30 minutes (`Grace`) from `max(HeadSeen, ReadyAt, askedAt)`, Step 2 proceeds
    and notes why.
  - **Checks on Ready:** before Step 2 handoff, any still-running counted checks
    wait up to `CheckGrace` (1 hour) from `max(HeadSeen, ReadyAt)`, after which
    Step 2 proceeds and its note names them. Without the App's Checks and Commit
    statuses read-only permissions, or with more than 100 checks, checks are
    skipped and `doctor` says which installations lack them.
- **Step 2 (Post-review human reviewer handoff — `HandOffReview`):** once a
  Ready pull request has not yet been handed off (`!ready_handed_off` and no
  prior agent comment matching `ReadyMarkerPrefix`, `<!-- agy-sdlc:ready `), has
  0 pending threads/checks/comments, has CodeRabbit review coverage (or `Grace`
  elapsed, `clean_merge`, or `coderabbit_off`), and its checks have settled:
  1. checks the ready note for credentials before writing anything;
  2. requests the repo config's `reviewers`, if it names any (idempotently,
     excluding the owner);
  3. posts the ready note tagged with `ReadyMarker(head)` (`AgentMarker`);
  4. records `ready_handed_off: true` in `prs/<repo>-<N>.json` and triggers the
     owner ready notification and ticket ready note
     ([orchestrate](/workflows/orchestrate.md)).

  Requesting reviewers before posting `ReadyNote` ensures a retry after a
  partial failure never posts duplicate notes, and `ReadyMarkerPrefix` keeps
  Step 2 at most once per pull request even if local state is lost. External
  already-Ready pull requests adopted via `flow.Adopt` are marked
  `ready_handed_off: true` on adoption so existing reviewers are not re-pinged
  (while still posting `@coderabbitai review` on unreviewed heads and running
  fix rounds), whereas adopted Draft pull requests run the full Draft → Step 1 →
  Ready → Step 2 flow. Acting on the review (asking, marking ready, handing off
  to reviewers, escalating, or unlabeling) that keeps failing goes to a person;
  a read failure is simply tried again.
- **Handed off,** at the cap or for any reason below, a draft the agent
  opened goes ready with the handoff, which says why, unless it is held.
  One that can't be readied doesn't hold the handoff back: the comment says
  so.

CodeRabbit is `coderabbitai[bot]` in the App config's `review_bots`, wherever
it is listed. Without it, nobody is asked, and a ready pull request hands off
once checks settle and nothing is left to fix.
Only its bot's own comments count, and its summary is its first comment
that starts with the summary marker, so a later reply can't stand in for it.

On the Free plan, CodeRabbit's GitHub app writes only a summary for private
repositories, with no threads. So the review that can find something to fix
is the CLI's on medium/high-risk changes before push; threads on GitHub come
with a paid plan.

**Which threads count.** The thread is unresolved, the agent doesn't have
the last word, and the thread is one of these:
- **The owner's or CodeRabbit's.** Their threads always count.
- **Anyone else's, once it is backed.** Nobody else's comment starts work by
  itself. A thread counts once the owner reacts to its first comment with
  👍 or ❤️, or replies in it. Or, for a teammate, one of the repo config's
  `reviewers`, once CodeRabbit replies in it. Anyone can summon CodeRabbit
  with `@coderabbitai`, so its reply backs a teammate's thread alone. The
  task says how each such thread was backed ([run](/workflows/run.md)).

Within those:
- Before the agent replies, every comment from the owner, a review bot, and
  the person who started a backed thread is something to do.
- After it replies, only a follow-up from the owner reopens the thread.
  CodeRabbit acknowledges fixes by default; if that counted, every
  acknowledgement would buy another round.
- **The agent's own words** are the owner's comments that carry the agent's
  marker: its replies, and its asks, handoffs and ready notes. Anyone can
  type the marker, but only the owner's account posts as the owner, so
  nobody else passes for the agent, and the owner's own comments, without
  the marker, are the owner's review.
- **The agent's replies aren't the owner's review.** GitHub files each reply
  in a thread as a review by its author, the owner. A review made only of
  marked replies is the agent's, so it neither restarts the round count nor
  lifts the label.
- Comments from anyone else are ignored.
- **Each asker's role goes with the task:** the owner, the review bot, a
  teammate, or another reviewer. Whose word comes first is the owner's,
  then CodeRabbit's, then a teammate's, and a matter of taste is the
  owner's to decide ([run](/workflows/run.md)).

**Failing checks start fix rounds.** A check of the head that failed, of
those that count, is taken up as a thread is, in the same round as any
threads, up to 10 a round, the rest waiting for the next if they still
fail. *Why:* the worker's checks run on the Mac, and CI often runs on
Linux, or runs checks the Mac can't.
- **What the agent gets:** each check's name, what it said of itself (a check
  run's title, summary and first 10 annotations, or a status's description),
  and its `Check.Text` (standard `CheckRun.text`, or a bounded 64 KiB
  credential-scrubbed tail of the failed GitHub Actions job log when `Text`
  was empty or a generic exit-code line, preserving trailing failure lines
  when trimmed to fit `queue.MaxItem`). It is the CI's text, so it is fenced
  as untrusted ([run](/workflows/run.md)).
- **What it answers:** a verdict on each, as for a thread: `fixed`;
  `invalid`, not this change's doing, such as a flaky test, an outage or a
  failure the base branch has too; or `needs_person`.
- **Once a head:** one comment answers them all, each with its verdict and
  note, tagged with a marker for its name and the head
  ([publish](/workflows/publish.md)), and the publisher records them in
  its own state. A check answered on a head, by either, isn't taken up
  again on it, so one judged not this change's doing doesn't loop. A fix
  pushes a new head, whose checks run again: a check that fails again
  starts another round, which counts toward the cap like any other.
- **What doesn't count:** a check the repo config's `ignore_checks` names,
  and CodeRabbit's own status.
- **Without the App's permission to read checks,** none is read, and none
  starts a round.

**Top-level owner conversation comments start fix rounds.** An unedited
top-level comment on the pull request's Conversation tab from the owner's
`User` account (`updatedAt == createdAt`, without the agent's marker, not
`/sync` and not a single-line `@coderabbitai` command) acts as owner review
activity: it lifts `needs-human` when posted after the label, resets the round
and active ticket spend counters, and joins the round as `P1`, `P2`… alongside
any pending review threads and failing checks.
- **Once per comment:** each comment has a positive GitHub `DatabaseID`
  (batched up to `10` normal comments per round, `20` when oversized comments
  occur, within `240 KiB` JSON, ignoring standalone `/sync`, quoted `> /sync`,
  and single-line `@coderabbitai` commands). On a
  normal round, the publisher posts one consolidated `publish.RoundReply`
  combining failing CI checks and top-level owner comments (or one
  `publish.RoundHandoff` when handing off; `publish.CommentsReply` is a thin
  wrapper over `RoundReply`), carrying
  `CommentMarker(commentID)` (`<!-- agy-sdlc:comment-<id> -->`) and advances
  `owner_comment_id` (or records out-of-order `answered_comment_ids` when an
  earlier oversized comment was skipped via `pr.skipped_comment_id`) in
  `prs/<repo>-<N>.json` (`flow.Adopt` seeds `owner_comment_id` past pre-adoption
  comments when taking over an external pull request; whole-round `NeedsHuman`
  handoffs record positive non-truncated comment IDs after posting the handoff
  comment without a separate `CommentsReply`, while `Truncated` comments stay
  unrecorded), so an answered comment
  never triggers another round.
- **Unedited only:** anyone with repository write access can edit an existing
  pull request comment on GitHub, so top-level owner comments require **both**
  `!Edited` (`lastEditedAt == nil`) and `UpdatedAt.Equal(CreatedAt)`, and
  edited agent replies carrying `CommentMarker` are ignored.

**Behind or in conflict.** *Why:* when `base_ref` advances under an open pull
request, blind server-side merges miss cross-PR semantic drift while eager
syncs on every `main` commit cause CI and review churn. Both conflicting and
behind-base pull requests go through the worker's verified 2-parent merge and
semantic harmonization flow ([run](/workflows/run.md),
[publish](/workflows/publish.md)), gated deterministically by lifecycle:
- **Detecting behind-base:** GitHub's `mergeStateStatus` reports `DRAFT` on
  drafts and `CLEAN` when strict status checks are off, while GraphQL
  `PullRequest.baseRefOid` stays frozen on conflicting pull requests and updates
  lazily, so [flow](/modules/flow.md) checks `publish.Behind` via GitHub's
  compare API (`behind_by > 0` or compare `status` `"behind"` / `"diverged"`,
  alongside `MergeState == "BEHIND"`) against the live target branch tip
  `baseRef.target.oid` (`BaseSHA`).
- **In conflict (`CONFLICTING`):** also checks `publish.Behind` against
  `BaseSHA` (falling back when compare returns `403` or `404`, and retrying
  transient compare errors) so a head that already contains `BaseSHA`—such as
  right after a merge push while GitHub recomputes `mergeable`, even if pushed
  manually without `synced_head`—clears any stale conflict timestamps and waits
  as already synced rather than planning a no-op merge. Otherwise it waits a
  settle window (`10` minutes of quiet after `BaseSHA` last changed, capped at
  `30` minutes from when the conflict was first observed on the head in
  `prs/<repo>-<N>.json`) so back-to-back merges into `main` coalesce into one
  merge commit. Once settled, it plans a conflict-resolution and harmonization
  round bound to `(HeadSHA, BaseSHA)`, bundling any pending review threads and
  failing checks into the same task. If `BaseSHA` already matches `synced_base`
  on `synced_head` (while GitHub's mergeability state catches up after pushing
  the merge commit), it waits; 3 failed attempts on `(HeadSHA, BaseSHA)`
  for a pure conflict sync (or on `HeadSHA` alone when review threads or failing
  checks are bundled) hand off to the owner, and a 3-way conflict on a protected
  path finishes `needs_human` without running `agy`.
- **Behind its base (no git conflict):** stays completely quiet while idle
  waiting for review, and syncs only at three discrete lifecycle gates (or on
  an explicit owner trigger):
  - **Before Draft → Ready promotion (Gate A):** once a draft's checks settle
    and it is ready for Step 1 (`MarkReady`), if behind `base_ref` and not
    yet synced as a draft (`draft_synced`), it runs one base-sync and
    harmonization pass against `BaseSHA` while still Draft (spending no
    CodeRabbit review) before marking ready for review.
  - **Piggybacked onto an active fix round (Gate B):** whenever pending review
    threads, failing checks, or top-level owner comments already start a fix
    round and the pull request is
    behind `base_ref`, `BaseSHA` joins that same round so merging `base_ref`
    and harmonizing happen in the same 2-parent commit at no extra round or
    push cost.
  - **Once `APPROVED` (Gate C), or on `/sync` / `--sync`:** once the pull
    request is approved (`reviewDecision == "APPROVED"` or a latest
    non-dismissed human `APPROVED` review with no active `CHANGES_REQUESTED` or
    `REVIEW_REQUIRED`; bot/agent reviews are ignored) and behind `base_ref`
    (at most once per approval cycle tracked by `approved_sync_at`, plus
    post-check catch-up when strict status checks require the branch to be
    current, waiting until `len(running checks) == 0`), or when the owner posts an
    unedited `/sync` comment on the pull request (`sync_comment_id`) or runs
    `agy-worker resolve --sync`, it runs one base-sync and harmonization pass
    coalescing everything merged to `base_ref` in the interim.

**The cap:** fix rounds triggered by review threads, failing checks, or
top-level owner comments carry an
`Agy-Round:` trailer, counted by author date, which survives a rebase, unlike
the commit date. Pure upstream base syncs (rounds with zero review threads,
zero failing checks, and zero owner comments) carry an `Agy-Sync:` trailer instead: they advance the
monotonic `seq` over the pull request's life so task IDs stay unique, without
counting against `max_rounds`.
- At `max_rounds` `Agy-Round:` commits since the owner's last review, 5 by
  default, a review, check, or owner-comment fix round (including one bundled
  with `CONFLICTING`) hands the pull request off; pure
  upstream base syncs (`Agy-Sync:`) are not blocked by `max_rounds`, while
  per-ticket token and review spend caps remain enforced.
- A new review from the owner starts the count again, and takes the label
  off if it was on.

**Handoffs:**
- **What happens:** the pull request gets the cap label (`needs-human`), is
  assigned to the owner, and gets a comment tagged with a hidden marker.
- **Posted once:** the marker lets later runs see that the handoff was already
  posted and nothing has happened since. Removing the label alone doesn't
  restart the rounds; only the owner's review does.
- **Finished:** the resolver records a handoff in its own state before it
  starts, since the label it adds stops the resolver from deciding again. A
  handoff cut short, such as by a comment that failed, is finished on the
  next pass, as long as it still applies: the pull request is open and
  labeled, the owner hasn't reviewed since the label went on, and no
  handoff comment from the agent has gone up since. Otherwise its record is
  dropped and the resolver decides afresh, so it never posts twice.
- **A draft** the agent opened goes ready for review with it, unless it is
  held.
- **Other triggers:**
  - a pull request with more than 100 review threads, or truncated pull request
    comments (`CommentsTruncated` with `OwnerCommentID < CommentsTailFromID`),
    more than the resolver reads, so some could go unseen (fail-closed);
  - a round that fails 3 times;
  - from [publish](/workflows/publish.md), a round that ends `needs_human`,
    or threads or checks that need the owner's decision, or a change that
    went up unreviewed or with bypassed blocking local CLI findings. A thread the agent judged mistaken gets its reason,
    and the work carries on, and so does a check it judged not the change's
    doing. A check left to the owner links to the pull request's checks,
    never to the link the CI gives;
  - from the [orchestrator](/workflows/orchestrate.md), fix rounds or review
    steps that keep failing.

## Configuration

From the App config ([app](/modules/app.md)):
- `owner`, whom the agent acts as, whose threads count and whose review
  restarts the count;
- `review_bots`, such as `coderabbitai[bot]`, whose threads count, and
  CodeRabbit among them the reviewer a ready pull request waits for before
  Step 2 reviewer handoff;
- `max_rounds`, 5 by default and between 1 and 15;
- `cap_label`, `needs-human` by default.

From the repo config ([repoconfig](/modules/repoconfig.md)): `reviewers`,
who are asked in Step 2 once a ready pull request's CodeRabbit review and
checks settle; `coderabbit_off`, with which the agent neither runs local CLI
review nor asks or waits for `@coderabbitai review` on Ready;
`coderabbit_pr_off`, which skips Ready `@coderabbitai review` comments and
waiting while keeping local CLI review enabled; `coderabbit_min_severity`
(`minor`, `major`, or `critical`; empty means every actionable thread counts),
which filters bot review threads explicitly tagged below that floor (plus
non-critical speculative `Question:` probes regardless of floor) unless
endorsed by the owner; `coderabbit_verify`, which is
PR-comment-only and evaluated independently of `coderabbit_off` and
`coderabbit_pr_off` (when `coderabbitai[bot]` is in `review_bots`, the resolver
asks `@coderabbitai verify` at most once per pull request on Ready prior to Step
2 handoff when triage risk is `medium` or `high`, without blocking reviewer
handoff, while CodeRabbit-side Verify setup remains manual per project); and
`ignore_checks`, the head's checks that count for nothing: neither drafts nor
ready pull requests wait for them, and they start no round. Short casual
top-level owner remarks (for example `"LGTM"`, `"thanks! 🚀"`, or `"👍"`)
neither start a fix round nor lift `needs-human`.

Only a thread that a bot such as CodeRabbit started is resolved, by the
publisher once its fix is pushed ([publish](/workflows/publish.md)). The
rest stay open for the people who started them, and so does any thread the
agent judged mistaken or left to the owner. Branch protection that requires
resolved conversations waits on them.
