---
type: Workflow
title: publish
description: How a result reaches GitHub in the owner's name, re-verified, pushed without overwriting, opened as a draft marked as the agent's or answered thread by thread, and resumed after a failure.
tags: [publisher, github, pull-requests, push]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/flow
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T23:06:00Z }
---

# publish

```sh
agy-worker publish --task FILE [--app ~/.agy-sdlc/github-app.json] [--config ...] [--state ...]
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

1. **Takes the task's lock** and reads its own record of the task
   ([the record](#the-record)).
2. **Reads `result.json`,** which must be for this task. It then takes the
   owner's login, renewed if it's due, and refuses one that isn't the
   owner's ([app](/modules/app.md)).
3. **Hands off a resolve task that needs a person.** The pull request is
   labeled, assigned to the owner, and given a comment with the reason and the
   agent's notes on every open thread. The command exits `2`.
4. **Refuses** anything else that isn't `ready_for_pr` or `unreviewed`.
5. **Builds the pull request's title and body** for a new task, and scans them
   for credentials on every attempt.
6. **Pushes, unless an earlier attempt already did, or a fix round answered
   its threads without a change.** An unreviewed change always brings
   one, so a result that says unreviewed but names no patch is refused
   first, before anything is recorded, held or posted for it:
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
   - **The commit's names:** the App's bot, looked up from the login,
     authors the commit, and the owner commits it. With `commit_author:
     owner`, for repositories whose push rules accept only people's
     addresses, the owner is the author too, and the message credits the
     bot in a `Co-authored-by` line.
   - **The commit message** is scanned for credentials.
   - **The push itself** is [Push](/modules/publish.md):
     - a fresh clone of the parent, with the patch applied
     - protected paths re-checked, and symlinks and submodules refused
     - every changed file scanned for credentials
     - one commit, pushed with a lease that refuses to overwrite anything.
       A fix round's push that a moved branch refuses says so, and the
       pull request is read again, so the round is planned again on its
       head as it is now
   - **The record:** the push is recorded at once.
7. **A new task: opens the pull request as a draft,** with the ticket key
   first in the title, so Jira's GitHub integration links it. If an open pull
   request from the branch already exists, opened by an attempt that crashed
   before recording it, that one is adopted instead. Then it is labeled
   `agent-authored`, as a step of its own. It asks nobody to review it yet:
   it stays a draft until CodeRabbit has had its say, and then
   [resolve](/workflows/resolve.md) makes it ready and asks the repository's
   reviewers. A repository that can't have drafts, as private ones on some
   plans can't, refuses one with a 422. Then the pull request opens ready,
   its footer says so, and it asks the reviewers at once.

   **An unreviewed change goes to the owner.** No CodeRabbit review covers
   it ([run](/workflows/run.md)), so its body says so where a review's
   result would be, quoting the worker's reason, and it asks no one else
   to review it. Once it is open and labeled:
   - the publisher records, in its own state, that the pull request holds a
     change no review covers. That keeps it a draft: the resolver never
     makes it ready, and no handoff does either, so only the owner can
     ([resolve](/workflows/resolve.md));
   - it is handed to the owner as any handoff is, labeled `needs-human`,
     assigned to them, with a comment saying why, but left a draft. Where
     drafts can't be, the label alone says it waits for them.

   The orchestrator then notifies the owner ([orchestrate](/workflows/orchestrate.md)).
8. **A resolve task: answers every thread and failing check, by the agent's
   verdict.** Each
   reply goes through the comment that started the thread, by the comment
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
   - **Unreviewed:** a fix no CodeRabbit review covers is pushed and its
     threads answered as any other. The pull request is then recorded as
     holding it, before the push, and handed to the owner, a draft kept
     one, with the worker's reason.
   - **Failing checks:** one comment answers the round's checks, by the
     names in the task: each one's verdict, "fixed in <sha>", "not this
     change's doing" or "left to the owner", and the agent's note, as code.
     It carries a marker for each check and the head they failed on, and
     the publisher records them answered in its own state, so the resolver
     takes none up again on that head ([resolve](/workflows/resolve.md)).
     One left to the owner, unanswered, or said fixed with nothing pushed
     goes in the handoff, linked to the pull request's checks, never to the
     CI's own link. The comment goes up once: a retry finds it recorded.

   Every thread then has the agent's answer as its last word, so it comes
   back only when someone replies to it. *Why:* left unanswered, a thread
   the agent declined came back on every round, and handed the pull
   request off each time, live on KodalityWasm #56.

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
  its request for CodeRabbit's review goes without it, as the bare command
  CodeRabbit reads.
- **A hidden marker** in the description and in every comment, which is how
  the resolver tells the agent's words from the owner's
  ([resolve](/workflows/resolve.md)). The tag is for people; the resolver
  goes by the marker alone.

*Why the owner's name and not the App's:* CodeRabbit skips a pull request a
bot opens, and didn't act on the App's bot asking it to review one, live on
KodalityWasm #54. And acting as the App took its private key on every
machine that ran the tool.

*Who reviews:* GitHub won't ask a pull request's author to review it, so the
owner is never asked. The repo config's `reviewers` are
([repoconfig](/modules/repoconfig.md)), and GitHub doesn't tell people about
their own actions, so the owner hears through a macOS notification
([orchestrate](/workflows/orchestrate.md)).

## The pull request

| Part | Holds |
|---|---|
| Title | `<KEY>: <ticket title>`, defused |
| Banner | the hidden marker, then that the agent wrote it in its owner's name |
| First line | `Closes owner/repo#N` for a GitHub issue, a link for any other ticket with a plain https URL, or else the key |
| What the agent says it did | its summary, in a code block |
| How the worker verified it | the last round's checks, then the review's result, with any non-blocking findings in a collapsed list; or, unreviewed, that no review covers it and the worker's reason |
| Footer | the task ID, its rounds and the model they ran on, reviews and tokens, when it goes ready and asks the repository's reviewers (or that it asked as it opened, where drafts can't be), or, unreviewed, that it waits for its owner, and how review rounds work |

All quoted text is defused ([publish package](/modules/publish.md)).

## The record

The publisher records each step as it happens, in its own state at
`<state>/published/<task>.json`: the run it publishes, by when its task
was issued, the push, the pull request and whether it
opened as a draft, its label, the review request of one that opened ready, the threads
answered, the handoff, why no review covers a change that went up unreviewed, and what failed in the last attempt. The record lives apart from the worker's outputs, which agent code
could rewrite. It decides what is pushed, opened and replied, so it is
checked on every read as well. A record that doesn't parse is refused whole.
A commit that isn't a full SHA is refused, and
so is any of these that isn't the task's own: a branch, a pull request, a
URL, or a thread. With `--outputs`, the worker's state root can be a
different one, which in production belongs to another user.

A record is done only when every step for its task is:
- a new task's pull request is open and labeled, and, unreviewed, handed
  to the owner;
- every one of a resolve task's threads is answered, each fixed bot thread
  resolved, and any handoff made, with or without a push;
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
