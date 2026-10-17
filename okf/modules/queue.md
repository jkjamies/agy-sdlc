---
type: Platform-Package
title: queue
description: The hand-off between the orchestrator and the worker, a directory where claiming a task is an atomic rename, results come back the same way, and a restart loses nothing.
tags: [queue, worker, hand-off]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/queue
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T08:00:00Z }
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
| `cancel/` | a mark for each claimed task the owner cancelled, by its claim | the orchestrator (`Cancel`) |

- **`Claim`** renames the oldest pending item into `claimed/`. A rename is
  atomic, so of two claimers exactly one wins. A test claims from six
  goroutines at once to prove it. Each claim is counted on the item: one
  claimed 3 times without a report is reported failed by the queue itself,
  so a worker that keeps dying on a task can't run it forever, and the
  orchestrator's attempt limit applies.
- **`Requeue`** puts every claimed item back. A worker calls it on start,
  since anything claimed then belonged to a worker that died. One the
  owner cancelled is reported `cancelled` instead: it never starts over.
- **`Cancel`** takes the owner's cancel of a task. One still pending is
  claimed, so no worker takes it meanwhile, and reported `cancelled`, as
  though it had run; one a worker holds gets a mark in `cancel/`, for the
  worker to stop it and report it so. `Cancelled(claim)` is how the worker
  asks, and a report on the claim clears its mark. Asking also marks the
  claim alive, its file's time, which no failure to mark keeps from
  answering.
- **`Pending`** tells the orchestrator a task is already waiting or running,
  so it is never queued twice.
- **`Results` and `Ack`** hand the reports to the orchestrator, and remove
  each once it has been applied.
- **`Finish`** takes a report only for an item that is claimed now. A
  report on one that isn't, as when a worker's start put it back, is
  `ErrNotClaimed`, which `Refused` counts as a refusal, like the socket's
  409: asking again won't change the answer.
- **Names** are checked against the item pattern before a file is touched,
  so a task ID can't reach outside the queue. A task matches by its whole ID,
  never as a suffix of another.
- **The queue's own directories** must be real directories, since a link
  would send its files anywhere.
- **`Finished`** tells the orchestrator a report is waiting to be collected,
  so a task that just finished isn't taken for lost.
- **A file the queue can't use** is moved to `rejected/` and doesn't hold up
  the rest: one that isn't a regular file, one over 256 KB, one that isn't
  JSON, a report naming a task other than its own, or one with an outcome
  nobody knows, which would otherwise fail every pass. Items are mode 600.
- **`Lock`,** when set, makes the operations of every `Dir` sharing it run
  one at a time. The orchestrator shares one between its passes and the
  worker socket.
- **`Pause` and `Resume`:** a file named `paused` at the queue's root holds
  every item where it is. `Claim` takes nothing while it is there, for
  whichever worker asks, in the orchestrator, through the socket or by
  itself, and the orchestrator's passes wait. Anything at that place pauses,
  even what can't be read. It lasts until `Resume`, across restarts, and
  says when it began.
- **`Snapshot`** lists what is pending, claimed and done, with when each was
  queued, from the files' names alone: nothing a worker wrote is read. The
  [page](/modules/page.md) shows it.
  - **A claim's `Seen`** is when its worker last asked after it, or claimed
    it, from its file's time. A worker running the task asks every 5
    seconds, so `Running` counts a claim as running only while it was
    asked after within `ClaimLapse`, 2 minutes. One a crashed worker left,
    which stays claimed until a worker starts and puts it back, runs
    nothing.

A report says only what the worker claims happened: publishing re-verifies
the result itself ([Security](/standards/security.md)). In the cloud the
queue is Pub/Sub ([Target architecture](/orientation/target-architecture.md)).

## Two users: the socket

When the worker runs as its own user, `agent-runner`, it touches no file of
the orchestrator's. The queue stays the orchestrator's own, mode 700, and the
worker reaches it through a Unix socket the orchestrator serves (`Server`,
`ListenUnix`), with `Remote` as the worker's end:

| Request | What it does |
|---|---|
| `POST /v1/requeue` | puts back what a crashed worker left claimed |
| `POST /v1/claim` | claims the oldest task, or answers 204 when there is none |
| `POST /v1/finish/<claim>` | hands in a report on a claim, with the files publishing reads |
| `POST /v1/cancelled/<claim>` | says whether the owner cancelled the task the claim holds |

- **The socket:** mode 660 in a group just for the two users, in a
  directory `ListenUnix` makes for it: owned by the orchestrator's user, mode
  750 in the group, in an existing directory that only root, this user, or
  a sticky bit governs, such as `/Users/Shared`. So only the group may
  connect, and nobody can put another socket in its place.
  - A group every user is in (`staff`, `everyone`, `admin` and the like), or
    the user's own primary group, is refused.
  - An existing directory is used only if it is already exactly that, so
    pointing the socket at another directory changes nothing about it.
  - A stale socket of this user's is replaced; anything else in its place
    is refused.
- **What a request may cost:** the claim, in the path, is checked before the
  body is read; one report is taken at a time; at most 4 connections are
  open at once, each closed after its answer, with read and idle timeouts.
  Every refusal is logged.
- **A report:**
  - It must name the claimed task, with an outcome the orchestrator knows.
    The task is the one the claim's own name says, and the claim must be
    live.
  - It brings at most four files, `result.json`, the patch it names, its
    last round's review log, and the end of that round's failing check's
    log, for the [page](/modules/page.md) and `show`. They are capped at
    1, 16 and 8 MB and 64 KiB. A check's log goes only under a name a
    report may carry. Names are plain and lowercase, so two can't be one
    file on macOS.
  - A report sent again after its answer was lost is taken as done. A
    worker that can't read its own files sends the report without them, as
    a failure, so the claim still closes.
- **Where the files go:** the orchestrator keeps them as
  `<outputs>/<task>/out/`, mode 600, in a directory of its own, which is
  where publishing reads the worker's outputs, and the page what a run
  left. It never reads a path the
  worker's user controls.
- **The worker's side:** it reads its files as regular files, from within
  the task's output directory. That is hygiene, not a boundary: the
  worker's user owns the directory and could write anything there, which is
  why the orchestrator trusts none of it and publishing re-verifies it all.
- **When the orchestrator restarts,** as it does when the owner runs
  `approve` or `retry`, the worker waits for the socket, about ten minutes
  at most, and tries a report again for a minute. A refusal isn't tried
  again: the worker logs it and moves on. A claim whose answer was lost may
  have gone through, so the worker, which holds no other claim then, puts
  any back before it claims again.
