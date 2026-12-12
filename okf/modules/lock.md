---
type: Package
title: lock
description: The locks that keep one run per task or pull request, bounded isolated agent slots, and serialized repo-copy fetches.
tags: [concurrency, locks]
resource: internal/platform/lock
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T05:33:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# lock

`Acquire(dir, name)` takes an exclusive `flock` on `<dir>/<name>.lock` without
waiting, and returns `ErrBusy` if another run holds it.
`AcquireWait(ctx, dir, name)` polls until it acquires `<dir>/<name>.lock`,
returning `errors.Join(ErrBusy, ctx.Err())` if `ctx` is cancelled while
waiting. `AcquireSlot(dir, prefix, maxSlots)` tries `<prefix>-1` through
`<prefix>-<maxSlots>` in order without waiting and returns the first free
1-based slot number and its release function, or `ErrBusy` when every slot is
held. The operating system drops each `flock` when the process exits, however
it exits, so a crashed run never leaves a stale lock. Names are lowercased, to
match macOS file systems, and must match `^[a-z0-9][a-z0-9._-]{0,127}$`.

The locks live in `<state>/locks/`:

| Lock | Held by | Why |
|---|---|---|
| `task-<id>` | `run`, `worker` (while running a task or clearing a crashed checkout), `publish`, and `resolve` while it writes a task | one run per task, so a publish never reads a result mid-write and startup cleanup skips live runs |
| `pr-<repo>-<n>` | `resolve` | one resolver run per pull request |
| `agent-1` .. `agent-<N>` | `worker.Execute`, for the whole task loop (`AcquireSlot`, up to `MaxConcurrency = 8`) | bounds parallel worker tasks on the machine and gives each run its own isolated `<work>/slot-<slot>/` checkout tree, schema file and session-scoped `--settings` rules ([worker](/modules/worker.md), [agy](/modules/agy.md)) |
| `copy-<name>` | `Copies.Clone` (`AcquireWait`), while it updates the bare copy of its repo and clones from it | serializes concurrent worker slots and read-only triage/planning passes cloning the same repo without failing with `ErrBusy` ([gitx](/modules/gitx.md)) |
| `verify-device-<hash>` | [verifier](/modules/verifier.md) (`AcquireDevice`, `DeviceLockName(platform, device)`) | serializes concurrent UI verification sessions targeting the same simulator or emulator device |
| `worker` | `agy-worker serve`, or `agy-orchestrator serve --shared-user` | one worker pool per machine, so the queue's claimed tasks are its own to put back after a crash ([worker](/modules/worker.md)) |
| `orchestrator` | `agy-orchestrator` | one writer of the task table |

They are always taken in that order, pull request then task then agent slot
then the copy, so they can't deadlock. The `orchestrator` and `worker` locks
are taken once, at the start, without waiting. `agy-orchestrator serve
--shared-user` holds both: its own under `--state`, and the worker's under
`--outputs`, the worker's state root there.
