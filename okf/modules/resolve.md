---
type: Platform-Package
title: resolve package
description: Fetching a pull request's review state and deciding whether it starts a fix round, waits, or goes to a person.
tags: [resolver, graphql, decision, cap]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/resolve
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T02:52:00Z }
---

# resolve package

`internal/resolve` is the decision behind the [resolve](/workflows/resolve.md)
command. It keeps no state of its own: everything it needs is on the pull
request.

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

**Drafts.** `Policy.ReviewBot` is the code reviewer a draft waits for,
CodeRabbit, with `Grace` and `Now` to judge how long it has waited.
`Decision.Promote`, with `Note`, says a draft should go ready: its review is
clean, or none is coming ([resolve](/workflows/resolve.md)). The fetch reads
what that takes: the pull request's node ID and draft state, the commit each
review was of, when each commit was committed, and when each comment was
last edited.
