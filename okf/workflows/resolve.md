---
type: Workflow
title: resolve
description: How review on an agent's pull request becomes a planned fix round or a handoff, covering whose threads count, the cap, failures and the task it writes.
tags: [resolver, review, fix-rounds, cap]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/flow
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T22:47:00Z }
---

# resolve

```sh
agy-worker resolve --repo NAME --pr N [--app ...] [--config ...] [--state ...]
agy-worker run --task <state>/tasks/<repo>-pr<N>-r<seq>.json       # as the worker's user
agy-worker publish --task <state>/tasks/<repo>-pr<N>-r<seq>.json   # as the publisher's
```

`resolve` plans one fix round; it never runs the agent. The
[orchestrator](/workflows/orchestrate.md) plans rounds the same way, through
[flow](/modules/flow.md), and queues them for the worker. It needs the App's key
to read the pull request and to hand it off, and the agent must run as a user
that can't read that key. So the round itself is the two commands after it.

## What it does

1. **Locks the pull request.** One resolver at a time per pull request.
2. **Reads the pull request** with a read-only token, using one GraphQL query
   ([resolve package](/modules/resolve.md)): the labels, when the cap label
   was last added, the reviews, the commits, the recent comments and the
   review threads.
3. **Decides,** as below.
4. **Plans the round, if there is one:**
   - **The task:** a resolve task with ID `<repo>-pr<N>-r<seq>`, where `seq`
     numbers the round over the pull request's whole life, so a later round
     never reuses an earlier one's directories.
   - **Failures:** if this round has already failed 3 times on the same head
     commit, the pull request is handed off instead. A failure leaves nothing
     on GitHub, so without that limit the same failing round would run on
     every trigger.
   - **The label:** comes off if the owner's review just lifted it.
   - **The file:** the task is written to `<state>/tasks/`, and the command
     prints the two commands that finish the round.

## The decision

**Which pull requests:** open, opened by the App's bot, from a branch in the
same repo, on an `agy/` branch. Anything else is left alone.

**When it waits:** while the cap label is on and the owner hasn't reviewed
since it was added, nothing runs. "Run nothing more on it" means exactly that.

**Which threads count.** The owner or a review bot (CodeRabbit) started the
thread, it is unresolved, and the agent doesn't have the last word.
- Before the agent replies, every comment from those reviewers is something
  to do.
- After it replies, only a follow-up from the owner reopens the thread.
  CodeRabbit acknowledges fixes by default; if that counted, every
  acknowledgement would buy another round.
- Comments from anyone else are ignored.

**The cap:** rounds are the commits with an `Agy-Round:` trailer, counted by
author date, which survives a rebase, unlike the commit date.
- At `max_rounds` rounds since the owner's last review, 3 by default, the pull
  request is handed off.
- A new review from the owner starts the count again, and takes the label
  off if it was on.

**Handoffs:**
- **What happens:** the pull request gets the cap label (`needs-human`), is
  assigned to the owner, and gets a comment tagged with a hidden marker.
- **Posted once:** the marker lets later runs see that the handoff was already
  posted and nothing has happened since. Removing the label alone doesn't
  restart the rounds; only the owner's review does.
- **Other triggers:**
  - a pull request with more than 100 review threads, more than the resolver
    reads, so some could go unseen;
  - a round that fails 3 times;
  - from [publish](/workflows/publish.md), a round that ends `needs_human`,
    or threads the agent declined.

## Configuration

From the App config ([CLI](/modules/cli.md)):
- `owner`, whose threads count and whose review restarts the count;
- `review_bots`, such as `coderabbitai[bot]`;
- `max_rounds`, 3 by default and between 1 and 10;
- `cap_label`, `needs-human` by default.

The resolver never resolves threads. Reviewers do, which also satisfies
branch protection that requires resolved conversations.
