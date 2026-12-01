---
type: Architecture
title: How work flows
description: How a ticket becomes a pull request and review becomes fix rounds, the files and records passed between the orchestrator and the worker, and the trust boundary each sits behind.
tags: [architecture, flow, trust-boundaries]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T05:33:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# How work flows

Two parts share the work. The **orchestrator** finds tickets, holds the
owner's GitHub login and does everything on GitHub in their name. The
**worker** runs the agent, the repo's checks and the CodeRabbit CLI, and
holds no GitHub token. Tasks reach the worker through a queue and come back
as reports, with the files publishing reads. Neither trusts what the other
wrote ([orchestrate](/workflows/orchestrate.md)).

Where they run depends on the machine:
- **Two users:** two processes. The worker runs as a user that can't read
  the owner's login, and the orchestrator runs no agent code.
- **A single-user Mac:** one program. `agy-orchestrator serve --shared-user`
  runs the worker's loop in its own process, as the owner
  ([worker](/modules/worker.md)).

```mermaid
flowchart TD
    TK["ticket, assigned to the owner and labeled AGY"] --> ORCH["orchestrator: triage, plan,<br/>the owner's approval when needed"]
    ORCH -->|task| Q[(queue)]
    Q --> RUN["worker: run<br/>clone, agy edits, checks, CodeRabbit CLI"]
    RUN -->|a new task that needs a person, or failed 3 times| NOTE[a note on the ticket]
    RUN -->|ready_for_pr| PUB["orchestrator: publish<br/>re-verify, push in the owner's name"]
    RUN -->|unreviewed| PUB
    PUB --> PR["pull request on agy/KEY,<br/>a draft until CodeRabbit has had its say"]
    PUB -->|unreviewed| HELD["a draft held for the owner,<br/>needs-human, assigned to them"]
    PR --> RES["orchestrator: resolve, every pass<br/>ask CodeRabbit, make ready, plan a round"]
    RES -->|threads to fix| Q
    RES -->|a cap, a thread for the owner or repeated failure| HO["handoff: needs-human,<br/>assigned to the owner"]
```

## A pull request's life

1. **A draft.** Publishing opens the pull request as a draft, or ready where
   the repository can't have drafts ([publish](/workflows/publish.md)). It
   is in the owner's name, through the App (or a fine-grained personal access
   token in `auth_mode: "token"`, [app](/modules/app.md)), and marked as the
   agent's work by a banner, the `agent-authored` label and, in `app` mode, the
   bot as the commits' author. CodeRabbit doesn't review a draft unless asked,
   so the orchestrator asks it once per head, with `@coderabbitai review`.
2. **Ready for review.** Once CodeRabbit has reviewed the head and nothing
   is left to fix, or 30 minutes pass without a review, the draft goes ready
   and the repository's reviewers are asked. The owner, its author in
   GitHub's eyes, hears through a notification on their Mac. A change that
   went up unreviewed, with CodeRabbit off for its repo or a review that
   failed, is different: it is handed to the owner at once and stays a
   draft until they make it ready ([publish](/workflows/publish.md)).
3. **Fix rounds.** Unresolved threads from the owner or CodeRabbit become a
   fix round, and so do a teammate's once the owner or CodeRabbit backs
   them. A round is a resolve task, through the queue, which the worker runs
   on the pull request's branch with the same checks. The agent gives each
   thread a verdict. Publishing pushes the fix and answers every thread: the
   fix and its commit, the reason a thread was mistaken, or the question
   for the owner ([resolve](/workflows/resolve.md)).
4. **A handoff.** The pull request goes to the owner, labeled `needs-human`,
   assigned to them, and with a comment that says why, and the owner is
   notified. That happens:
   - at `max_rounds` (`5` by default) since the owner's last review, or at the ticket's spend
     cap;
   - when a round needs a person, or a thread needs the owner's decision;
   - when a round fails 3 times on one head;
   - when the pull request has more threads than the resolver reads;
   - or when the orchestrator's own steps on it keep failing: publishing,
     or acting on its review, 10 times in a row, or reading it for a day
     ([orchestrate](/workflows/orchestrate.md)).

   The owner's next review starts rounds again.
5. **The end.** Once the pull request is merged or closed, its record ends,
   and the ticket never starts again.

## The files and records

| File | Written by | Read by | Holds |
|---|---|---|---|
| the task | the orchestrator, into the queue, or `resolve` into a task file; or a person | the worker | the [task](/modules/task.md): repo, base branch, ticket text, plan, budget, when this run of it was issued, and for a fix round the pull request and its threads |
| the report | the worker, into the queue | the orchestrator | the task, the outcome and the reason, which move only the record waiting for them |
| `result.json` | the worker | the orchestrator, publishing and resolve | the outcome, the reason, every round's checks and review, the tokens and reviews used, and for a fix round which threads were fixed |
| `change.patch` | the worker | publishing | the binary diff of the verified change against its parent commit |
| the task table | the orchestrator | the orchestrator | a [record](/modules/store.md) per ticket: its state and history, its pull request, its spend, and the messages waiting to be posted |
| the publish record | publishing | publishing | which run it publishes, by when its task was issued, what was pushed and opened, and which steps failed, so a retry redoes only those |
| `prs/<repo>-<N>.json` | resolve | resolve | when it first saw the pull request's head, when it asked CodeRabbit about it, and a handoff it hasn't finished |
| `<task>.attempts.json` | resolve | resolve | how often a fix round has failed on one commit |

Where they live:
- **The worker's checkouts** are under the **work root**,
  `~/.agy-sdlc/work/<task>`, the only place `agy` may write.
- **Its git directories and outputs** are under the **state root**,
  `~/.agy-sdlc/state`, out of the agent's reach ([run](/workflows/run.md)).
  So is the copy of each repo it keeps between runs, in `copies/`, which a
  run fetches into and clones from ([gitx](/modules/gitx.md)).
- **The queue** is `~/.agy-sdlc/queue`. When the worker runs as its own
  user, the queue stays the orchestrator's: the worker claims tasks and
  hands in reports, with the outputs publishing reads, through a Unix socket
  the orchestrator serves ([queue](/modules/queue.md)).
- **Everything else** is in the orchestrator's own state,
  `~/.agy-sdlc/orchestrator`: the table, the publish records, the planned
  rounds, `prs/` and the locks.

## Trust boundaries

| Process | Runs agent-written code | Holds | Trusts |
|---|---|---|---|
| the worker: `agy-worker serve`, or `run` by hand, or with `--shared-user` the orchestrator's own process | yes: the agent itself, the repo's setup and checks | its own sign-ins, to agy and CodeRabbit, any MCP keys it is given, and the SSH agent, for the clone alone ([Machine setup](/tooling/machine-setup.md)). No GitHub token: it refuses to start as a user that can read the owner's login, unless `--shared-user` says this is a single-user machine | nothing the agent says; it reads the working tree |
| the orchestrator: `agy-orchestrator serve`, or `publish` and `resolve` by hand | only with `serve --shared-user`, which runs the worker's loop in its process | the owner's GitHub login: in `app` mode an 8-hour token it renews, which can do what the owner, the App's permissions and its installations all allow, or in `token` mode a fine-grained personal access token scoped to its chosen repositories and permissions ([githubauth](/modules/githubauth.md), [app](/modules/app.md)) | nothing in the worker's reports and outputs: publishing re-checks the parent commit, the patch and every text it posts, and resolve counts only threads the owner or CodeRabbit started or backed |

*Why the split:* the worker executes code the agent wrote, as its own user
and with network access, and a process it starts can outlive it. On the same
user as the owner's login, that code could read the login. So the worker
belongs to a user that can't, and the orchestrator, which needs the login,
runs no agent code ([Security](/standards/security.md)). A single-user
machine has no such user: whichever process starts the checks, they run as
the owner and can read the login. There the orchestrator runs the tasks
itself, which `serve --shared-user` acknowledges, and the separate worker
stays for a second user.

## By hand

Each step also runs as a command of its own, joined by the same files:

```sh
agy-worker run --task FILE                # as the worker's user
agy-worker publish --task FILE            # needs the owner's GitHub login
agy-worker resolve --repo NAME --pr N     # plans a round into <state>/tasks/
```

They exit `0` when done: ready for a pull request, published, or nothing to
do. They exit `2` when a person is needed, and `1` when they failed.
