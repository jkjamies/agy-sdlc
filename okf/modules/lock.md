---
type: Platform-Package
title: lock
description: The locks that keep one run per task or pull request and one agent per machine.
tags: [concurrency, locks]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/lock
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T05:33:00Z }
---

# lock

`Acquire(dir, name)` takes an exclusive `flock` on `<dir>/<name>.lock` without
waiting, and returns `ErrBusy` if another run holds it. The operating system
drops the lock when the process exits, however it exits, so a crashed run
never leaves a stale lock. Names are lowercased, to match macOS file systems,
and must match `^[a-z0-9][a-z0-9._-]{0,127}$`.

The locks live in `<state>/locks/`:

| Lock | Held by | Why |
|---|---|---|
| `task-<id>` | `run`, `publish`, and `resolve` while it writes a task | one run per task, so a publish never reads a result mid-write |
| `pr-<repo>-<n>` | `resolve` | one resolver run per pull request |
| `agent` | `run`, for the whole loop | `agy`'s write permission covers the entire work root, so two agents at once could write into each other's checkouts |
| `copy-<name>` | a run, while it updates the copy of its repo and clones from it | one run at a time uses a copy ([gitx](/modules/gitx.md)) |
| `worker` | `agy-worker serve`, or `agy-orchestrator serve --shared-user` | one worker per machine, so the queue's claimed tasks are its own to put back after a crash ([worker](/modules/worker.md)) |
| `orchestrator` | `agy-orchestrator` | one writer of the task table |

They are always taken in that order, pull request then task then agent then
the copy, so they can't deadlock. The `orchestrator` and `worker` locks are
taken once, at the start, without waiting. `agy-orchestrator serve
--shared-user` holds both: its own under `--state`, and the worker's under
`--outputs`, the worker's state root there.
