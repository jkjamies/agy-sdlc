---
type: Workflow
title: publish
description: How a result reaches GitHub in the owner's name, independently re-verified (including 2-parent merges, two-tier protected/review-held paths, symlinks, and credentials), pushed with a lease, opened as a draft or branch-only commit, answered thread by thread, and resumed safely after failures.
tags: [publisher, github, pull-requests, push]
resource: internal/publisher/flow
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:cursor, at: 2026-11-12T16:10:00Z }]
---

# publish

```sh
agy-worker publish --task FILE [--app ~/.agy-sdlc/github-app.json]
                   [--state DIR] [--outputs DIR] [--work DIR]
                   [--owner-login LOGIN]
```

`publish` puts a task's result on GitHub in the owner's name, with their
login, through the GitHub App ([app](/modules/app.md)), and marks it as the
agent's ([whose work it shows as](#whose-work-it-shows-as)). The
[orchestrator](/workflows/orchestrate.md) runs the same steps through
[flow](/modules/flow.md). It never touches
the agent's checkout, and it takes nothing in `run`'s output on trust: the
checks ran agent-written code as the worker's user, and that code could have
rewritten the output after `run` ended.

## What it does

```mermaid
flowchart TD
    LOCK["1. Lock ordering<br/>resolve: pr-<repo>-<N> THEN task-<id><br/>new: task-<id> (then pr-<repo>-<N> to persist Risk)"]
    READ["2. Validate result.json & owner GitHub login<br/>(resolve: check PR still open → ErrPRNotOpen)"]
    REVER["3. Independent Re-Verification (publish.Push)<br/>fresh clone + optional 2-parent shallow deepening & 3-way merge<br/>symlink alias expansion (depth 8 / 256) · 2-tier protected/held check · secretscan"]
    PRE["4. BeforePush Guard<br/>adopt identical already-pushed tip · if resolve edits review-held paths:<br/>persist Unreviewed & EnsureDraftState (rollback on ErrBranchMoved/ErrPushRejected)"]
    PUSH["5. Lease-Protected Push<br/>agy/<KEY>, agy/sched-<id> (no_pr), or PR branch<br/>(Agy-Round: / Agy-Sync: / Refs: / Agy-Task: trailers)"]
    DELIVER["6. Deliver on GitHub<br/>no_pr → done · new → Draft PR + agent-authored + held draft if unreviewed/bypassed/held<br/>resolve → per-thread replies + 1 consolidated RoundReply or RoundHandoff (<= 60 KiB)"]

    LOCK --> READ --> REVER --> PRE --> PUSH --> DELIVER
```

1. **Takes locks in deadlock-free order** (`pr-<repo>-<N>` first via
   `lock.AcquireWait` then `task-<id>` for `KindResolve`; `task-<id>` for
   `KindNew`, acquiring `pr-<repo>-<N>` after opening the PR to persist
   `prRecord.Risk`) and reads its own publish record
   ([the record](#the-record)).
2. **Reads `result.json`,** which must be for this task. It then takes the
   owner's login, renewed if it's due, and refuses one that isn't the
   owner's ([app](/modules/app.md)). For a resolve task, it reads the pull
   request's state on GitHub and refuses with `ErrPRNotOpen` if the pull
   request has already merged or closed, before escalating, holding, pushing,
   or posting replies.
3. **Hands off a resolve task that needs a person.** The pull request is
   labeled, assigned to the owner, and given a comment with the reason and the
   agent's notes on every open item (advancing `owner_comment_id`—or recording
   `answered_comment_ids` when `pr.skipped_comment_id` held back an earlier
   oversized comment—with `Published.CommentsAnswered` only for positive IDs
   from non-truncated `P1`… owner comments after the handoff succeeds, leaving
   truncated comments unchanged and without posting `CommentsReply`). The command exits `2`.
4. **Refuses** anything else that isn't `ready_for_pr` or `unreviewed`.
5. **Builds the pull request's title and body** for a new task, and scans them
   for credentials on every attempt.
6. **Pushes, unless an earlier attempt already did, or a non-sync fix round
   answered its threads without a change.** An unreviewed change on a non-sync
   task always brings a patch, so a result that says unreviewed without a patch
   (and without `pr.base_sha`) is refused first, before anything is recorded,
   held or posted for it; a base sync (`pr.base_sha != ""`) always pushes its
   2-parent merge commit (`parents: [head_sha, base_sha]`), even when the
   3-way merged tree matches `head_sha` with an empty patch:
   - **The patch** is read from the output directory by its base name only (or
     empty on a base sync whose merged tree equals `head_sha`).
   - **The parent (and merge parent):**
     - A resolve task's change must have been made on the pull request's head;
       when `pr.base_sha` is set, `result.merge_parent` must match `pr.base_sha`
       and be on `base_ref`, checked through GitHub's compare API.
     - A new task's parent must be on the base branch (`base_branch`, or
       `base_ref` for a branch-only scheduled task), checked through
       GitHub's compare API, so a doctored result can't bring in commits the
       patch doesn't show.
   - **The branch:**
     - A fix goes to the pull request's branch.
     - A branch-only scheduled task (`no_pr: true`) goes to `schedule_branch`
       (`agy/sched-<id>`), creating the branch when `base_ref` is `base_branch`
       and fast-forwarding it with a lease when `base_ref` is `schedule_branch`.
     - Any other new change goes to `agy/<ticket key>`, keeping the key's case
       because Jira links branches by the uppercase key.
   - **The commit's names:** in `app` mode, the App's bot, looked up from the
     login, authors the commit, and the owner commits it; with
     `commit_author: owner`, for repositories whose push rules accept only
     people's addresses, the owner is the author too, and the message credits
     the bot in a `Co-authored-by` line. In `token` mode (where `bot.Login` is
     empty), the owner authors and commits the change with no `Co-authored-by`
     line.
   - **The commit message** uses `CommitMessage` (whose subject is the
     bracket-sanitized `Title(t)`), `SyncMessage` (`chore: sync #<N> with <base>`
     with `Agy-Sync: <seq>`) for a pure upstream base sync with zero review
     threads and zero failing checks, or `FixMessage` (`chore: address review
     on #<N>, fix round <seq>` with `Agy-Round: <seq>`), each carrying a
     `Refs: <key>` trailer before `Agy-Task:` when `t.Ticket.Key` is valid, and
     is scanned for credentials.
   - **The push itself** is [Push](/modules/publish.md):
     - a fresh clone of the parent (plus `merge_parent` with progressive
       shallow deepening `--depth 64` → `--deepen=256` → `--deepen=1024` →
       `--unshallow` until `hasCompleteMergeBase` succeeds on a base sync),
       with the patch applied to the index
     - protected and review-held paths re-checked (expanding committed and
       index symlink aliases up to depth `8` / `256` aliases, failing closed
       on overflow; on a base sync, running an independent `git merge
       --no-commit --no-ff` of `parent` and `merge_parent` to compute
       `expectedProtected`, `expectedHeld`, and `cleanMergeTree`, refusing
       any hard-protected 3-way conflict or agent edit, recording review-held
       edits in `Pushed.Held`, and setting `CleanMerge = cleanMergeTree != ""
       && finalTree == cleanMergeTree`; on `no_pr` branch-only tasks, merging
       `Held` into hard-protected paths), and submodules and added or modified
       symlinks refused (allowing, on a base sync, only a symlink already
       unchanged at `parent` or `merge_parent` or a submodule deletion already
       present in `merge_parent`)
     - every changed file scanned for credentials against its `parent` (and
       `merge_parent` on a base sync) blob plus, lazily via
       `secretscan.Baseline`, the committed `HEAD` (and `merge_parent`) blobs
       of all staged non-submodule paths so pre-existing exact-match fixture
       tokens moved or split across files pass while any distinct new token
       hash fails
     - one commit (`commit-tree -p <parent> -p <merge_parent>` on a base sync),
       pushed with a lease that refuses to overwrite anything.
       A fix round's push that a moved branch refuses says so, and the
       pull request is read again, so the round is planned again on its
       head as it is now
   - **The record:** the push is recorded at once.
7. **A new task: opens the pull request as a draft** (unless `no_pr` is set,
   in which case the push to `schedule_branch` finishes the task without
   opening a pull request), with the clean, defused ticket title (appending
   `" (<KEY>)"` for Jira tickets when the key is not already present so Jira's
   GitHub integration links it without breaking Conventional Commit prefixes). If an open pull
   request from the branch already exists, opened by an attempt that crashed
   before recording it, that one is adopted instead. Then it is labeled
   `agent-authored`, as a step of its own. It asks nobody to review it yet:
   it stays a draft until its checks settle and any Gate A base sync finishes,
   then [resolve](/workflows/resolve.md) marks it ready (Step 1), posts
   `@coderabbitai review` (and risk-gated `@coderabbitai verify` when enabled)
   on Ready, and requests the repository's reviewers once CodeRabbit review and
   checks settle (Step 2). A repository that can't have drafts, as private ones
   on some plans can't, refuses one with a 422. Then the pull request opens
   ready, its footer says so, and [resolve](/workflows/resolve.md) handles
   Ready-phase CodeRabbit review and Step 2 reviewer requests once review and
   checks settle.

   **An unreviewed change, one with bypassed blocking CLI findings, one that
   modified review-held paths, or one whose local UI verification was
   unverifiable in `gate` mode goes to the owner.** An unreviewed change has no CodeRabbit review covering it
   ([run](/workflows/run.md)), a `ready_for_pr` change with bypassed blocking
   (`critical`/`major`) CLI findings (`Result.HasBypassedBlocking()`, refused when
   `no_pr` is set) lists a defused summary of every bypassed CLI finding in its
   body for manual review, a change that modified review-held paths
   (the union after applying `cfg.Held` to both `Result.ProtectedFiles` and the
   publisher's recorded held files from `Pushed.Held`, refused before pushing
   with `publish.Scrub`-redacted filenames when `no_pr` is set) lists the
   modified review-held files in its body and handoff comment
   (`ProtectedSummary`), and a change whose local UI verification ended
   `unverifiable` in `gate` mode (`Published.UIUnverified`, refused when `no_pr`
   is set; `failed` UI verification in `gate` mode is refused outright) records
   the scrubbed UI verification summary for manual confirmation; none of them asks anyone else to review it yet. Once it is
   open and labeled:
   - the publisher records, in its own state, that the pull request is held (for
     an unreviewed change, bypassed blocking CLI findings, modified
     review-held files, or unverifiable local UI verification). That keeps it a draft: the resolver never
     makes it ready, and no handoff does either, so only the owner can
     ([resolve](/workflows/resolve.md));
   - it is handed to the owner as any handoff is, labeled `needs-human`,
     assigned to them, with a comment saying why, but left a draft (exiting `2`
     on the CLI). For an unreviewed, bypassed-finding, or UI-unverifiable change where drafts
     aren't supported on the repository, the label alone says it waits for them;
     a change that modified review-held files refuses `NoDrafts` with an error
     before opening or handing off a ready pull request.

   The orchestrator then notifies the owner ([orchestrate](/workflows/orchestrate.md)).
8. **A resolve task: answers every thread, failing check, and top-level owner
   comment, by the agent's verdict.** Each
   thread reply goes through the comment that started the thread, by the comment
   ID in the task, never the result's. It quotes the agent's words as code,
   with anything that looks like a credential withheld, and carries the
   agent's marker.
   - **Fixed:** "Fixed in <sha>: `<what changed>`". When a bot such as
     CodeRabbit started the thread, it is resolved too; a person's thread
     stays open for them to confirm.
   - **Invalid:** "Not changed: the agent judged this thread mistaken", and
     its reason. The work carries on.
   - **Needs a person,** for a choice that is the owner's, a doubt, or what
     can't be done: "This needs the owner's decision", and the agent's
     question. Once every thread is answered, the pull request goes to the
     owner for these alone, with `needs-human`.
   - **Not believed:** a thread the result doesn't answer, or one it says it
     fixed when nothing was pushed, needs a person.
   - **Unreviewed, bypassed blocking CLI findings, or modified review-held paths:** for a fix no CodeRabbit review
     covers, one with bypassed blocking local CLI findings, or one that modified
     review-held paths, `pushWithGuards` checks `remoteTip` first (adopting an
     identical already-pushed commit after a crash), then runs `Change.BeforePush`
     to persist `Unreviewed` in `prs/<repo>-<N>.json` and—when the round
     modifies review-held files—convert an already-ready pull request back to a
     draft (`EnsureDraftState`, refusing to push if draft conversion fails or
     drafts are unsupported; rolling back `Unreviewed` if `EnsureDraftState`,
     `ErrBranchMoved`, or `ErrPushRejected` aborts a newly held push), then
     answers its threads and comments and hands the pull request
     to the owner (`Escalate` / `EscalateDraft`, keeping a draft one) with the
     worker's reason, bypassed summary, or modified review-held file list.
   - **Failing checks and top-level owner comments (one consolidated top-level
     comment per round):** rather than posting separate `check-*`, `comment-*`,
     and `handoff` comments that repeat `needs_person` notes, `answerThreads`
     posts at most one top-level pull request comment for the round:
     - When no item needs a person and the round is not held, it posts
       `publish.RoundReply` carrying every `CheckMarker(head, name)` and
       non-omitted `CommentMarker(commentID)` before `AgentMarker`, answering
       each check (`fixed in <sha>`, `not this change's doing`) and owner
       comment (after verifying via `resolve.Fetch` that no unedited agent
       reply carrying `CommentMarker`—and, when checks are pending, matching
       `CheckMarker` headers via `resolve.ChecksAnswered`—is already on GitHub,
       restoring `CommentsAnswered` and `ChecksAnswered` before posting; a
       lookup failure defers posting so retries never duplicate comments).
     - When any thread, check, or owner comment needs a person—or the round is
       unreviewed, bypassed blocking CLI findings, or modified review-held
       files—`publish.Escalate` / `publish.EscalateDraft` posts one
       `publish.RoundHandoff` carrying `HandoffMarker`, every `CheckMarker`,
       and every non-omitted `CommentMarker` before `AgentMarker`, listing
       fixed/declined check and comment outcomes once and listing
       `needs_person` items once under `Needs a person:`: every `needs_person`
       failing check (linking to the pull request's checks, never the CI's own
       link) and top-level owner comment stays listed, while review threads
       needing a person list at most 30 (`10` or `0` under compact presets when
       bounding the comment within 60,000 bytes) with an `And <N> more.` count
       so the owner checks the pull request for any unlisted threads (truncated
       comments with `OmitMarker` never emit `CommentMarker` or advance
       `owner_comment_id`).
     - In both paths, the publisher reconciles `answered_checks` and
       `owner_comment_id` (or `answered_comment_ids` above an unanswered
       `pr.skipped_comment_id`) in `prs/<repo>-<N>.json` so retries and later
       rounds never re-run answered items, and the
       [orchestrator](/workflows/orchestrate.md) skips queuing a duplicate PR
       `HandOff` in `stepFailed` when `flow.Publish` already escalated on the
       PR (`p.HandedOff == true`).

   Every thread then has the agent's answer as its last word, so it comes
   back only when someone replies to it. *Why:* left unanswered, a thread
   the agent declined would come back on every round and hand the pull
   request off each time.

## Whose work it shows as

GitHub shows everything the publisher does as the owner's, with the App's
badge beside their name. So the work carries marks of its own:
- **The banner:** the description opens by saying the agent wrote the pull
  request and opened it in its owner's name, through the App.
- **The label:** `agent-authored`, so the agent's pull requests can be
  listed apart.
- **The commits:** authored by the App's bot, `<slug>[bot]`, unless the
  repository's push rules call for the owner, with the bot as co-author.
- **A visible tag,** "🤖 **agy-sdlc agent:**", opening every comment the
  agent posts on a pull request: its replies, ready notes and handoffs. Only
  its bare CodeRabbit commands (`@coderabbitai review` via `AskCodeRabbit` and
  `@coderabbitai verify` via `AskCodeRabbitVerify`) go without it so CodeRabbit
  parses them cleanly.
- **Hidden HTML markers** placed on header lines **above** `AgentMarker`
  (`<!-- agy-sdlc:agent -->`), while untrusted text runs `neutralizeHTMLComment`
  (`<!--` → `<!\u200b--`) so third parties cannot forge markers:
  - `<!-- agy-sdlc:agent -->` (`AgentMarker`): identifies agent-authored PR
    bodies and comments when paired with the owner's author login.
  - `<!-- agy-sdlc:handoff -->` (`HandoffMarker`): deduplicates handoff
    comments.
  - `<!-- agy-sdlc:review-asked <sha> -->` (`AskMarker`) and
    `<!-- agy-sdlc:verify-asked <sha> -->` (`VerifyMarker`): deduplicates
    Ready-phase CodeRabbit review and once-per-PR verify asks.
  - `<!-- agy-sdlc:ready <sha> -->` (`ReadyMarker`): ensures Step 2
    `HandOffReview` posts at most once per pull request.
  - `<!-- agy-sdlc:check-<16hex> <sha> -->` (`CheckMarker`) and
    `<!-- agy-sdlc:comment-<id> -->` (`CommentMarker`): makes failing-check
    and top-level owner-comment replies idempotent across retries and polls.

*Why the owner's name and not the App's:* CodeRabbit skips a pull request a
bot opens, and doesn't act on the App's bot asking it to review one. And
acting as the App took its private key on every machine that ran the tool.

*Who reviews:* GitHub won't ask a pull request's author to review it, so the
owner is never asked. The repo config's `reviewers` are
([repoconfig](/modules/repoconfig.md)), and GitHub doesn't tell people about
their own actions, so the owner hears through a macOS notification
([orchestrate](/workflows/orchestrate.md)).

## The pull request

| Part | Holds |
|---|---|
| Title | `<ticket title>`, defused (or sanitized `TitleWithOverride` from optional `DefaultPRAuthor`, keeping trailing ` (<KEY>)` for Jira tickets when not already present) |
| Banner | the hidden marker, then that the agent wrote it in its owner's name |
| First line | `Closes owner/repo#N` for a GitHub issue, a link for any other ticket with a plain https URL, or else the key |
| What the agent says it did | its summary in a code block (or sanitized `BodyWithAuthor` summary / filled `BaseSHA` repository PR template with checkboxes forced unchecked, sign-offs/HTML comments stripped, and unterminated `<!--` neutralized, failing open to the code block) |
| How the worker verified it | the last round's checks, then the local CodeRabbit CLI review outcome: skipped for a low-risk `new` PR (`review_skipped_reason: "low_risk"`) or a `resolve` PR fix round (`review_skipped_reason: "resolve"`), clean, addressed CLI findings awaiting CodeRabbit PR review confirmation alongside any declined or non-blocking findings, `<details><summary>Verification questions</summary>` for speculative `Question:` probes (when reviewed), any bypassed `needs_person` CLI findings summarized for manual review, a `**Review-held files need manual review.**` warning when review-held paths changed, or, when `unreviewed`, that no review covers it and the worker's reason |
| Footer | the task ID, its rounds and the model they ran on, reviews and tokens, when it goes ready and asks the repository's reviewers after CodeRabbit review settles (including on repositories that cannot open drafts), or, when held (unreviewed, bypassed blocking CLI findings, or modified review-held files), that it waits for its owner, and how review rounds work (including unedited top-level owner comments lifting `needs-human`) |

All quoted text is defused ([publish package](/modules/publish.md)).

## The record

The publisher records each step as it happens, in its own state at
`<state>/published/<task>.json`: the run it publishes, by when its task
was issued, the push (`CleanMerge`, `HeldFiles`), the pull request and whether
it opened as a draft, its label, the threads, checks, and top-level owner
comments answered (`Answered`, `ChecksAnswered`, `CommentsAnswered`,
`Resolved`), `ReviewStats` and `ReviewDispositions`, the handoff, why the PR is
held (`Unreviewed`, `Bypassed`, or `Protected` review-held paths), and what
failed in the last attempt. The record lives apart from the worker's outputs, which agent code
could rewrite. It decides what is pushed, opened and replied, so it is
checked on every read as well. A record that doesn't parse is refused whole.
A commit that isn't a full SHA is refused, and
so is any of these that isn't the task's own: a branch, a pull request, a
URL, or a thread. With `--outputs`, the worker's state root can be a
different one, which in production belongs to another user.

A record is done only when every step for its task is:
- a new task's pull request is open and labeled, and, when unreviewed,
  holding bypassed blocking CLI findings, or modifying review-held files
  (`Protected != ""`), handed to the owner (or, for a
  `no_pr` task, its commit is pushed to `schedule_branch`);
- every one of a resolve task's threads, failing checks, and top-level owner
  comments is answered (`Answered`, `ChecksAnswered`, `CommentsAnswered`),
  each fixed bot thread resolved, and any handoff made, with or without a push;
- or a resolve task that needed a person was handed off.

Until then, the next `publish` redoes only the missing steps. Once a record
is done, it refuses to publish that run's result again.

- **A step failed:** say a reply to a thread returned a 502. The record
  keeps what was done, and the next `publish` makes only the missing reply.
- **A crash after the push was recorded:** the record shows no pull request
  yet, so the next `publish` opens one, or adopts the one the crashed attempt
  opened.
- **A crash between the push and the record:** the retry's push meets the
  lease, sees the branch already holds an identical commit (the same tree,
  parent, author and message), and adopts it.
- **Another run of the task:** a record is for one run, named by when
  its task was issued ([task](/modules/task.md)), so another run's starts
  over, done or not, before anything in it is checked or counts. That covers
  a ticket the owner retried, and a fix round planned again under the same
  ID after a handoff that pushed nothing. What the earlier run did is not
  this run's. If its branch is still on GitHub, the new push meets the lease
  and fails, naming the branch, unless the branch holds an identical commit,
  which is adopted. Only the orchestrator and the resolver issue tasks, so
  nothing the worker writes, such as when its result says it finished, can
  start a record over.

## Exit codes

`0` when published, `2` when handed to a person, `1` when a step failed or
the result wasn't ready.
