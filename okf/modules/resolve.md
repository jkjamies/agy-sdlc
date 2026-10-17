---
type: Platform-Package
title: resolve package
description: Fetching a pull request's review state and deciding whether it starts a fix round, waits, or goes to a person.
tags: [resolver, graphql, decision, cap]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/resolve
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T02:13:00Z }
---

# resolve package

`internal/resolve` is the decision behind the [resolve](/workflows/resolve.md)
command. It keeps no state of its own: what it needs is on the pull request,
except when the publisher first saw its head, which comes in the `Policy`.

## Fetch

`Fetch(ctx, api, owner, repo, number, capLabel)` reads, in one GraphQL query:

| What | How much | Why |
|---|---|---|
| state, author, branches, head commit, fork flag, title, body, URL | — | the gates, and the resolve task |
| `mergeable` and `mergeStateStatus` | — | a conflict with the base, and a branch behind it where the repository requires it to be current |
| labels | first 50 | whether the cap label is on |
| label events | last 50 | when the cap label was last added |
| reviews | last 100 | the owner's latest review |
| commits, with author dates | last 100 | the rounds |
| comments on the pull request | last 50 | earlier handoffs |
| review threads | first 100, with `totalCount` | the work. More than 100 marks the pull request truncated |
| comments per thread | the first, and the last 30 | who started it, and who has the last word |

`FetchChecks(ctx, api, owner, repo, number, head)` reads the head's checks
in a query of its own: the first 100 of its `statusCheckRollup`, of the
very commit `Fetch` read the pull request at, by its SHA, so the two agree
though the branch moves between them. It reads each check run's name,
state, title, summary, link and App, and each commit status's context,
state, description, link and creator. Each becomes a `Check` that is
running, failed or done. A check run's summary is its title and summary,
then its first 10 annotations, each as `<level> <path>:<line>: <message>`:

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

- `Act`, with `Round` (counted since the owner's last review) and `Seq`
  (counted over the pull request's life);
- or `Cap`, to hand off;
- or neither, with a reason.

The order:

1. **Gates.** The pull request must be open, the agent's, not from a fork,
   and on a `BranchPrefix` branch. The agent's (`agentPR`) is one the
   owner's account, a `User`, opened, with `AgentMarker` in its
   description.
2. **Waiting.** If the cap label is on and the owner hasn't reviewed since it
   was added, stop.
3. **Truncation.** If there are more threads than were read, hand off.
   **Conflict.** If `Mergeable` is `CONFLICTING`, hand off: the agent
   never merges or rewrites a branch, and no fix round settles it.
4. **Threads.** Keep those that are unresolved, count, and still have
   something pending. A thread counts when one of `Reviewers` started it,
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
5. **Nothing to do** if no thread is left, nor any failing check, but for
   a ready pull request whose `MergeState` is `BEHIND` where
   `RequiresCurrent` says its base requires branches to be current, which
   `BEHIND` alone doesn't: then `Decision.Update`, once for its head,
   unless `UpdateAsked` says the publisher already asked. One still behind
   `UpdateWait` after that is handed off.
6. **The cap.** Count commits with an `Agy-Round:` trailer authored after the
   owner's last review. At `MaxRounds`, hand off, unless the agent already
   posted a handoff (found by `HandoffMarker`) after both that review and the
   last round.
7. **Act.** Otherwise act, with `Unlabel` set when the owner's review lifted
   the cap label.

The tests pin each rule, including two cases an independent review found: a bot's
acknowledgement reopening a thread, and a rebase making old rounds count
again.

**Drafts.** `Decision.Promote`, with `Note`, says a draft should go ready
([resolve](/workflows/resolve.md)).
- **Who it waits for:** `Policy.ReviewBot`, which `ReviewBotFrom(bots)` sets
  to `CodeRabbit` when it is among the configured review bots, wherever it
  is listed. Only a bot's own reviews and comments count (`AuthorType`), and
  its summary is its first comment that starts with the summary marker.
- **What counts as its review:** a review of the head, or the head as the
  newest commit in the summary's recent-review section, once it has stood
  for `Settle`. Its rate-limit notice names commits too, so the rest of the
  summary is never read for one.
- **How long:** `HeadSeen`, `Grace` and `Now`. A zero `HeadSeen`, or one
  after `Now`, waits.
- **Its checks:** a draft that would go ready waits while any of
  `PR.Checks` runs that counts: not named in `IgnoreChecks`, in any case,
  and not the `ReviewBot`'s own. After `CheckGrace` from `HeadSeen` it goes
  ready, with a note that names them.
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
- **Asking:** with `AskReview`, a draft whose head CodeRabbit hasn't
  reviewed gets `Decision.Ask` until the agent's request tagged `AskMarker` is
  on the pull request, or the publisher recorded making it (`AskedAt`). The
  wait then counts from the later of `HeadSeen` and that request. The
  publisher leaves `AskReview` off for a repo whose config turns CodeRabbit
  off.
- **Held:** with `Held`, the pull request holds a change no CodeRabbit
  review covers, so a draft never gets `Decision.Promote`: once asked about,
  it waits for the owner to make it ready. It is still asked about, once
  for each head, even while the cap label is on, so CodeRabbit's review is
  there when the owner looks.
- **Unfinished handoffs:** `Unfinished(pr, policy)` says whether a handoff
  the publisher recorded is still to finish: open, labeled, no owner review
  since the label, and no handoff comment from the agent since.
- **Once per head:** `Decision.Noted` says the agent already posted the note
  tagged `ReadyMarker`, on a try that failed after it.
- **What the fetch adds:** the node ID and draft state; `WasReady`, from the
  pull request's ready-for-review and convert-to-draft events (the
  connection's counts ignore its type filter, so the nodes say); the commit
  each review was of; who wrote the pull request, each review and each
  comment, and whether as a `User` or a `Bot`; the description; each
  review's body and comments; and the reactions on each thread's first
  comment, 20 at most.

The draft tests read CodeRabbit's real summaries, trimmed and with their IDs
zeroed, from `testdata/`.
