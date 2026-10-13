---
type: Platform-Package
title: queue
description: The hand-off between the orchestrator and the worker, a directory where claiming a task is an atomic rename, results come back the same way, and a restart loses nothing.
tags: [queue, worker, hand-off]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/queue
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T22:47:00Z }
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

Every name is checked against the item pattern before a file is touched, so
a task ID can't reach outside the queue. Items are mode 600.

A report says only what the worker claims happened: publishing re-verifies
the result itself ([Security](/standards/security.md)). In the cloud the
queue is Pub/Sub ([Target architecture](/orientation/target-architecture.md)).
