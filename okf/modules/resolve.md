---
type: Platform-Package
title: resolve package
description: Fetching a pull request's review state and deciding whether it starts a fix round, waits, or goes to a person.
tags: [resolver, graphql, decision, cap]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/resolve
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T04:37:00Z }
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
| labels | first 50 | whether the cap label is on |
| label events | last 50 | when the cap label was last added |
| reviews | last 100 | the owner's latest review |
| commits, with author dates | last 100 | the rounds |
| comments on the pull request | last 50 | earlier handoffs |
| review threads | first 100, with `totalCount` | the work. More than 100 marks the pull request truncated |
| comments per thread | the first, and the last 30 | who started it, and who has the last word |

## Decide

`Decide(pr, policy)` returns a `Decision`:

- `Act`, with `Round` (counted since the owner's last review) and `Seq`
  (counted over the pull request's life);
- or `Cap`, to hand off;
- or neither, with a reason.

The order:

1. **Gates.** The pull request must be open, authored by the bot, not from a
   fork, and on a `BranchPrefix` branch.
2. **Waiting.** If the cap label is on and the owner hasn't reviewed since it
   was added, stop.
3. **Truncation.** If there are more threads than were read, hand off.
4. **Threads.** Keep those that are unresolved, were started by one of
   `Reviewers`, and still have something pending:
   - Before the bot's first reply, any comment from `Reviewers` is pending.
   - After a reply, only comments from `FollowUps` are, which is the owner
     alone.
   - Logins match the way GitHub reports them: REST says `name[bot]` where
     GraphQL says `name`.
5. **Nothing to do** if no thread is left.
6. **The cap.** Count commits with an `Agy-Round:` trailer authored after the
   owner's last review. At `MaxRounds`, hand off, unless the bot already posted
   a handoff (found by `HandoffMarker`) after both that review and the last
   round.
7. **Act.** Otherwise act, with `Unlabel` set when the owner's review lifted
   the cap label.

The tests pin each rule, including two cases an independent review found: a bot's
acknowledgement reopening a thread, and a rebase making old rounds count
again.

**Drafts.** `Decision.Promote`, with `Note`, says a draft should go ready
([resolve](/workflows/resolve.md)).
- **Who it waits for:** `Policy.ReviewBot`, which `ReviewBotFrom(bots)` sets
  to `CodeRabbit` when it is among the App's review bots, wherever it is
  listed. Only a bot's own reviews and comments count (`AuthorType`), and
  its summary is its first comment that starts with the summary marker.
- **What counts as its review:** a review of the head, or the head as the
  newest commit in the summary's recent-review section, once it has stood
  for `Settle`. Its rate-limit notice names commits too, so the rest of the
  summary is never read for one.
- **How long:** `HeadSeen`, `Grace` and `Now`. A zero `HeadSeen`, or one
  after `Now`, waits.
- **The App's own comments** count only from its bot account (`byBot`): its
  replies, handoffs, ready notes and requests. A user can take the bot's
  bare name.
- **Asking:** with `AskReview`, a draft whose head CodeRabbit hasn't
  reviewed gets `Decision.Ask` until the bot's request tagged `AskMarker` is
  on the pull request, or the publisher recorded making it (`AskedAt`). The
  wait then counts from the later of `HeadSeen` and that request.
- **Unfinished handoffs:** `Unfinished(pr, policy)` says whether a handoff
  the publisher recorded is still to finish: open, labeled, no owner review
  since the label, and no handoff comment from the bot since.
- **Once per head:** `Decision.Noted` says the bot already posted the note
  tagged `ReadyMarker`, on a try that failed after it.
- **What the fetch adds:** the node ID and draft state; `WasReady`, from the
  pull request's ready-for-review and convert-to-draft events (the
  connection's counts ignore its type filter, so the nodes say); the commit
  each review was of; and who wrote each review and comment.

The draft tests read CodeRabbit's real summaries, trimmed and with their IDs
zeroed, from `testdata/`.
