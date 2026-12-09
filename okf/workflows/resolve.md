---
type: Workflow
title: resolve
description: How review on an agent's pull request becomes a planned fix round or a handoff, covering whose threads count, the cap, failures and the task it writes.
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
agy-worker resolve --repo NAME --pr N [--sync] [--app ...] [--state ...]
agy-worker run --task <state>/tasks/<repo>-pr<N>-r<seq>.json       # as the worker's user
agy-worker publish --task <state>/tasks/<repo>-pr<N>-r<seq>.json   # as the publisher's
```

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
   bounded 64 KiB credential-scrubbed log tail from GitHub Actions for failed
   same-repo jobs whose `Text` is empty or only a generic exit-code line,
   falling back cleanly to the GraphQL summary on `403`/`404` when `Actions:
   Read-only` is absent), and via GitHub's compare API whether
   the head is behind the base branch (`publish.Behind`). It records when it
   first saw the head commit, any conflict settle timestamps, and its base-sync
   watermarks in its own state (`prs/<repo>-<N>.json`). A handoff it started
   there and didn't finish is finished first.
3. **Decides,** as below.
4. **Plans the round, if there is one:**
   - **The task:** a resolve task with ID `<repo>-pr<N>-r<seq>`, where `seq`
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

**Which pull requests:** open, from a branch in the same repo, and either:
- opened by the agent: on an `agy/` branch, by the owner's account, with the
  agent's marker in the description ([publish](/workflows/publish.md));
- or adopted by the owner ([orchestrate](/workflows/orchestrate.md)): recorded
  as adopted in the publisher's pull request state with its allowed head
  branch, opened by the owner's account, and on that branch (never `main`,
  `master` or the pull request's base branch).

Anything else is left alone, the owner's other pull requests and any a bot
opened among them.

**When it waits:** while the cap label is on and the owner hasn't reviewed (or
posted an unedited top-level conversation comment other than `/sync` or a
single-line `@coderabbitai` command)
since it was added, nothing runs. "Run nothing more on it" means exactly that.
A held draft, below, is still asked about, once for each head, so
CodeRabbit's review and/or verify run is there when the owner looks; its
threads wait for them like any others.

**A held draft stays one.** A pull request the publisher pushed a change to
that no CodeRabbit review covers, that carries bypassed blocking local CLI
findings, or that modified review-held paths (`instruction_files`, `.agents/`,
`**/CODEOWNERS`, `.coderabbit.yaml`/`.yml`) holds it for good, by the publisher's own
record ([publish](/workflows/publish.md)). Then the resolver never makes it
ready, whatever CodeRabbit says or however long it waits, and no handoff
readies it: the owner does, once they have looked. Fix rounds still run on
it after their review or top-level conversation comment, as on any other.

**A draft goes ready once CodeRabbit has had its say.** A new pull request
opens as a draft ([publish](/workflows/publish.md)), and nobody is asked to
review it until then:
- **Threads to fix:** the owner's and CodeRabbit's threads on the draft
  start fix rounds, as below. Each round ran the CodeRabbit CLI clean before
  it was pushed.
- **Reviewed:** CodeRabbit reviewed the head, and nothing is left to fix.
  That takes positive evidence about that very commit:
  - a review of it, which paid plans post;
  - or the head as the newest commit of the recent-review section in the
    summary comment CodeRabbit edits in place, once that summary has stood
    for 2 minutes, so the threads of the review it describes have landed.

  A summary that doesn't name the head, as while a review is in progress or
  after one failed, is no review. Nor is the commit range in its
  rate-limit notice, which names the commits it would have reviewed.
- **Asked:** by default CodeRabbit doesn't review a draft unless asked. So,
  unless the repo config sets `coderabbit_off`, for each head of the agent's
  draft the agent asks once, in the owner's
  name, with the fixed comment `@coderabbitai review`, tagged with the head
  (`AskMarker`) and `AgentMarker`, and waits for that review. Independently,
  when `coderabbit_verify` is enabled for the repo (opt-in, default off) and
  `coderabbitai[bot]` is in `review_bots`, the same draft-head ask path also
  posts the fixed comment `@coderabbitai verify` (tagged with `VerifyMarker`
  and `AgentMarker`) at most **once per pull request** (initial draft head
  only, skipping follow-up `Agy-Round:` / `Agy-Sync:` heads)—on both normal
  drafts and held drafts (including `coderabbit_off: true` +
  `coderabbit_verify: true`), as
  its own separate comment whenever both review and verify are due—and persists
  `verify_asked_at` across head changes in `prs/<repo>-<N>.json` (also
  recognizing any prior owner + `AgentMarker` `<!-- agy-sdlc:verify-asked `
  comment across heads) so follow-up PR fix rounds never automatically
  re-trigger `@coderabbitai verify` (developers can comment `@coderabbitai
  verify` manually when warranted). `coderabbit_verify` is strictly PR-comment-only
  (the worker never invokes `coderabbit verify` locally), and CodeRabbit-side
  Verify configuration (environment, user journeys, and keeping auto-verify
  manual/on-demand) is managed manually per project. Draft → Ready promotion never waits for or
  parses the Verify run, and `coderabbitai[bot]` check runs and statuses remain
  excluded from counted checks. It records both requests in its own state too,
  so they hold once comments are no longer among the recent
  ones. A skip from before it asked is no review. CodeRabbit doesn't act on the
  request when the App's bot makes it, which is why the agent acts as the
  owner; if it doesn't, the draft goes ready when the wait runs out. When a
  draft's new head came from a clean 3-way base sync (`clean_merge`: zero
  conflict resolutions and zero harmonization edits beyond the 3-way merge of a
  head already covered before the sync), it goes ready once its checks settle
  without re-asking `@coderabbitai review` or `@coderabbitai verify`. Only
  drafts are asked about: once a pull request is ready (or on post-ready fix
  rounds, `WasReady` non-held drafts, or non-held handoffs), neither command
  fires automatically.
- **No review in time:** rate-limited, skipped, or nothing about the head,
  for 30 minutes from the later of when the resolver first saw the head and
  when it asked. The first time is its own, since no date on a commit says
  when it was pushed. It goes ready.
- **Its checks:** once nothing else holds it back, a draft waits for the
  head's checks that are still running: its check runs, such as GitHub
  Actions jobs, and its commit statuses, read with the pull request in a
  query of their own. A check the repo config's `ignore_checks` names
  doesn't count, nor does CodeRabbit's own status, whose review it waits
  for as above. An hour from when the resolver first saw the head, it goes
  ready with some still running, and its note names them. A check that
  failed starts a fix round instead, as below. Reading checks takes the App's Checks and
  Commit statuses permissions, read-only. Without them, or with more than
  100 checks, a draft is decided as before, without its checks, and
  `doctor` says which installations lack them.
- **Made a draft again:** a pull request that has been ready before is a
  draft by someone's choice. The resolver doesn't make it ready again,
  though fix rounds still run on it.
- **Going ready:**
  1. checks the note that says why for credentials, before writing anything;
  2. asks the repo config's `reviewers`, if it names any. GitHub won't ask
     the owner to review a pull request in their own name, so the owner
     hears through a notification ([orchestrate](/workflows/orchestrate.md));
  3. posts the note, tagged with the head;
  4. marks it ready, last.

  A failure leaves a draft to try again. Asking twice is harmless, and a
  retry finds the note it already posted, so each head gets one. Acting on
  the review, by asking, promoting, handing off or unlabeling, that keeps
  failing goes to a person, as publishing does; a read that fails is simply
  tried again ([orchestrate](/workflows/orchestrate.md)).
- **Handed off,** at the cap or for any reason below, a draft the agent
  opened goes ready with the handoff, which says why, unless it is held.
  One that can't be readied doesn't hold the handoff back: the comment says
  so.

CodeRabbit is `coderabbitai[bot]` in the App config's `review_bots`, wherever
it is listed. Without it, nobody is asked, and a draft goes ready once
nothing is left to fix.
Only its bot's own comments count, and its summary is its first comment
that starts with the summary marker, so a later reply can't stand in for it.

On the Free plan, CodeRabbit's GitHub app writes only a summary for private
repositories, with no threads. So the review that can find something to fix
is the CLI's, before every push; threads on GitHub come with a paid plan.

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
- **Once per comment:** each comment has a positive GitHub `DatabaseID`. On a
  normal round, the publisher posts one conversation reply (`publish.CommentsReply`) carrying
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
  pull request comment on GitHub, so edited top-level owner comments and edited
  agent replies carrying `CommentMarker` are both ignored.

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
  - **Before Draft → Ready promotion (Gate A):** once a draft's review and
    checks are done and it is ready to promote, if behind `base_ref` and not
    yet synced as a draft (`draft_synced`), it runs one base-sync and
    harmonization pass against `BaseSHA` before marking ready for review.
  - **Piggybacked onto an active fix round (Gate B):** whenever pending review
    threads or failing checks already start a fix round and the pull request is
    behind `base_ref`, `BaseSHA` joins that same round so merging `base_ref`
    and harmonizing happen in the same 2-parent commit at no extra round or
    push cost.
  - **Once `APPROVED` (Gate C), or on `/sync` / `--sync`:** once the pull
    request is approved (`reviewDecision == "APPROVED"` or a latest
    non-dismissed human `APPROVED` review with no active `CHANGES_REQUESTED` or
    `REVIEW_REQUIRED`) and behind `base_ref` (at most once per approval cycle
    tracked by `approved_sync_at`, plus post-check catch-up when strict status
    checks require the branch to be current), or when the owner posts an
    unedited `/sync` comment on the pull request (`sync_comment_id`) or runs
    `agy-worker resolve --sync`, it runs one base-sync and harmonization pass
    coalescing everything merged to `base_ref` in the interim.

**The cap:** fix rounds triggered by review threads or failing checks carry an
`Agy-Round:` trailer, counted by author date, which survives a rebase, unlike
the commit date. Pure upstream base syncs (rounds with zero review threads and
zero failing checks) carry an `Agy-Sync:` trailer instead: they advance the
monotonic `seq` over the pull request's life so task IDs stay unique, without
counting against `max_rounds`.
- At `max_rounds` `Agy-Round:` commits since the owner's last review, 5 by
  default, a review or check fix round hands the pull request off; pure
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
  - a pull request with more than 100 review threads, more than the resolver
    reads, so some could go unseen;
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
  CodeRabbit among them the reviewer a draft waits for;
- `max_rounds`, 5 by default and between 1 and 15;
- `cap_label`, `needs-human` by default.

From the repo config ([repoconfig](/modules/repoconfig.md)): `reviewers`,
who are asked when a draft goes ready; `coderabbit_off`, with which the
agent never asks CodeRabbit for a review; `coderabbit_verify`, which is
PR-comment-only (the resolver asks `@coderabbitai verify` at most once per pull
request, initial draft head only, without blocking promotion, while
CodeRabbit-side Verify setup remains manual per project); and
`ignore_checks`, the head's
checks that count for nothing: a draft doesn't wait for them, and they
start no round.

Only a thread that a bot such as CodeRabbit started is resolved, by the
publisher once its fix is pushed ([publish](/workflows/publish.md)). The
rest stay open for the people who started them, and so does any thread the
agent judged mistaken or left to the owner. Branch protection that requires
resolved conversations waits on them.
