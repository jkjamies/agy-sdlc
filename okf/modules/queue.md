---
type: Platform-Package
title: queue
description: The hand-off between the orchestrator and the worker, a directory where claiming a task is an atomic rename, results come back the same way, and a restart loses nothing.
tags: [queue, worker, hand-off]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/queue
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T01:50:08Z }
---

# queue

`internal/queue` carries tasks from the [orchestrator](/workflows/orchestrate.md)
to the worker, and outcomes back. The local queue is a directory with three
parts:

| Directory | Holds | Who writes it |
|---|---|---|
| `pending/` | tasks waiting, named `<20-digit time>-<task id>.json`, so they sort oldest first | the orchestrator (`Push`) |
| `claimed/` | tasks a worker is running | the worker (`Claim`) |
| `done/` | the worker's reports: task ID, outcome, reason, time | the worker (`Finish`) |

- **`Claim`** renames the oldest pending item into `claimed/`. A rename is
  atomic, so of two claimers exactly one wins. A test claims from six
  goroutines at once to prove it.
- **`Requeue`** puts every claimed item back. A worker calls it on start,
  since anything claimed then belonged to a worker that died.
- **`Pending`** tells the orchestrator a task is already waiting or running,
  so it is never queued twice.
- **`Results` and `Ack`** hand the reports to the orchestrator, and remove
  each once it has been applied.
- **`Finish`** takes a report only for an item that is claimed now.

## Two users: the socket

When the worker runs as its own user, `agent-runner`, it touches no file of
the orchestrator's. The queue stays the orchestrator's own, mode 700, and the
worker reaches it through a Unix socket the orchestrator serves (`Server`,
`ListenUnix`), with `Remote` as the worker's end:

| Request | What it does |
|---|---|
| `POST /v1/requeue` | puts back what a crashed worker left claimed |
| `POST /v1/claim` | claims the oldest task, or answers 204 when there is none |
| `POST /v1/finish` | hands in a report, with the files publishing reads |

- **The socket:** mode 660 in one group, the one both users share, in a
  directory the orchestrator's user owns and nobody else may write, 750. So
  only the group may connect, and nobody can put another socket in its
  place. A stale socket of this user's is replaced; anything else in its
  place is refused.
- **A report's files:** only `result.json`, the patch it names, and its last
  round's review log, capped at 1, 16 and 8 MB. Each must be a plain name,
  or a plain name under `logs/`. The worker reads them as regular files,
  never through a link and never from outside the task's output directory.
- **Where they go:** the orchestrator keeps them as `<outputs>/<task>/out/`,
  mode 600, in a directory of its own. That is where publishing reads the
  worker's outputs, so it never reads a path the worker's user controls.
- **What it trusts:** nothing. The task is the one the claim's own name
  says, the claim must be live, and the report must name the same task. The
  files are re-verified by publishing like any outputs.

- **Names** are checked against the item pattern before a file is touched,
  so a task ID can't reach outside the queue. A task matches by its whole ID,
  never as a suffix of another.
- **The queue's own directories** must be real directories, since a link
  would send its files anywhere.
- **`Finished`** tells the orchestrator a report is waiting to be collected,
  so a task that just finished isn't taken for lost.
- **A file the queue can't use** is moved to `rejected/` and doesn't hold up
  the rest: one that isn't a regular file, one over 256 KB, one that isn't
  JSON, or a report naming a task other than its own. Items are mode 600.

A report says only what the worker claims happened: publishing re-verifies
the result itself ([Security](/standards/security.md)). In the cloud the
queue is Pub/Sub ([Target architecture](/orientation/target-architecture.md)).
