---
type: Workflow
title: publish
description: How a result reaches GitHub as the App, re-verified, pushed without overwriting, opened as a pull request or answered thread by thread, and resumed after a failure.
tags: [publisher, github-app, pull-requests, push]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/flow
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T16:47:00Z }
---

# publish

```sh
agy-worker publish --task FILE [--app ~/.agy-sdlc/github-app.json] [--config ...] [--state ...]
```

`publish` puts a task's result on GitHub as the GitHub App. The
[orchestrator](/workflows/orchestrate.md) runs the same steps through
[flow](/modules/flow.md). It never touches
the agent's checkout, and it takes nothing in `run`'s output on trust: the
checks ran agent-written code as the worker's user, and that code could have
rewritten the output after `run` ended.

## What it does

1. **Takes the task's lock** and reads its own record of the task
   ([the record](#the-record)).
2. **Reads `result.json`,** which must be for this task. It then mints an
   installation token for the one repo, with Contents, Pull requests and Issues
   write ([githubapp](/modules/githubapp.md)).
3. **Hands off a resolve task that needs a person.** The pull request is
   labeled, assigned to the owner, and given a comment with the reason and the
   agent's notes on every open thread. The command exits `2`.
4. **Refuses** anything else that isn't `ready_for_pr`.
5. **Builds the pull request's title and body** for a new task, and scans them
   for credentials on every attempt.
6. **Pushes, unless an earlier attempt already did:**
   - **The patch** is read from the output directory by its base name only.
   - **The parent:**
     - A resolve task's change must have been made on the pull request's head.
     - A new task's parent must be on the base branch, checked through
       GitHub's compare API, so a doctored result can't bring in commits the
       patch doesn't show.
   - **The branch:**
     - A fix goes to the pull request's branch.
     - A new change goes to `agy/<ticket key>`, keeping the key's case
       because Jira links branches by the uppercase key.
   - **The commit message** is scanned for credentials, and the App's bot
     user is looked up.
   - **The push itself** is [Push](/modules/publish.md):
     - a fresh clone of the parent, with the patch applied
     - protected paths re-checked, and symlinks and submodules refused
     - every changed file scanned for credentials
     - one commit by the bot, pushed with a lease that refuses to overwrite
       anything
   - **The record:** the push is recorded at once.
7. **A new task: opens the pull request as a draft,** with the ticket key
   first in the title, so Jira's GitHub integration links it. If an open pull
   request from the branch already exists, opened by an attempt that crashed
   before recording it, that one is adopted instead. It asks nobody to
   review it yet: it stays a draft until CodeRabbit has had its say, and
   then [resolve](/workflows/resolve.md) makes it ready and asks the owner.
   A repository that can't have drafts, as private ones on some plans
   can't, refuses one with a 422. Then the pull request opens ready, its
   footer says so, and it asks the owner for review at once.
8. **A resolve task: answers the threads.**
   - Each fixed thread gets the reply `Fixed in <sha>.` through the comment
     that started it, using the comment ID from the task, never from the
     result.
   - Threads the agent didn't fix hand the pull request to the owner, with
     its notes.

## The pull request

| Part | Holds |
|---|---|
| Title | `<KEY>: <ticket title>`, defused |
| First line | `Closes owner/repo#N` for a GitHub issue, a link for any other ticket with a plain https URL, or else the key |
| What the agent says it did | its summary, in a code block |
| How the worker verified it | the last round's checks, then the review's result, with any non-blocking findings in a collapsed list |
| Footer | the task ID, rounds, reviews and tokens, when it goes ready for review (or that it asked as it opened, where drafts can't be), and how review rounds work |

All quoted text is defused ([publish package](/modules/publish.md)).

## The record

The publisher records each step as it happens, in its own state at
`<state>/published/<task>.json`: the run it publishes, by when its task
was issued, the push, the pull request and whether it
opened as a draft, the review request of one that opened ready, the threads
answered, the handoff, and what failed in the last attempt. The record lives apart from the worker's outputs, which agent code
could rewrite. It decides what is pushed, opened and replied, so it is
checked on every read as well. A record that doesn't parse is refused whole.
A commit that isn't a full SHA is refused, and
so is any of these that isn't the task's own: a branch, a pull request, a
URL, or a thread. With `--outputs`, the worker's state root can be a
different one, which in production belongs to another user.

A record is done only when every step for its task is:
- a new task's pull request is open;
- every one of a resolve task's fixed threads is answered, and any handoff
  is made;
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
  start a record over. A record from before records named their run is
  taken as this run's, as it was then.

## Exit codes

`0` when published, `2` when handed to a person, `1` when a step failed or
the result wasn't ready.
