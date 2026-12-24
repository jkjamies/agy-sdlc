---
type: Package
title: queue
description: The hand-off between the orchestrator and the worker, a directory where claiming a task is an atomic rename, results come back the same way, and a restart loses nothing.
tags: [queue, worker, hand-off]
resource: internal/platform/queue
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T08:00:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# queue

`internal/platform/queue` carries tasks from the [orchestrator](/workflows/orchestrate.md)
to the worker, and outcomes back (split across `queue.go`, `pause.go`,
`remote.go`, and `server.go`). The local queue is a directory with four active subdirectories
(plus `rejected/` for invalid items and a `paused` marker file):

| Directory | Holds | Who writes it |
|---|---|---|
| `pending/` | tasks waiting, named `<20-digit time>-<task id>.json`, so they sort oldest first | the orchestrator (`Push`) |
| `claimed/` | tasks a worker is running | the worker (`Claim`) |
| `done/` | the worker's reports: task ID, outcome, reason, `keep_outputs`, optional bounded `telemetry` (`DoneTelemetry`), time | the worker (`Finish`) |
| `cancel/` | a mark for each claimed task the owner cancelled, by its claim | the orchestrator (`Cancel`) |

- **`Claim`** renames the oldest pending item into `claimed/`. A rename is
  atomic, so of two claimers exactly one wins. A test claims from six
  goroutines at once to prove it. Each claim is counted on the item: one
  claimed 3 times without a report is reported failed by the queue itself
  (preserving `KeepOutputs` when `Task.Resume` is true),
  so a worker that keeps dying on a task can't run it forever, and the
  orchestrator's attempt limit applies.
- **`Requeue`** puts every claimed item back. A worker calls it on start,
  since anything claimed then belonged to a worker that died. One the
  owner cancelled is reported `cancelled` instead (preserving `KeepOutputs`
  when `Task.Resume` is true): it never starts over.
- **`Cancel`** takes the owner's cancel of a task. One still pending is
  claimed, so no worker takes it meanwhile, and reported `cancelled` (with
  `KeepOutputs` when `Task.Resume` is true), as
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
  the rest: one that isn't a regular file, one over `MaxItem` (`256 KiB`, encoded
  via `EncodeItem` as indented JSON), one that isn't
  JSON, a report naming a task other than its own, one with an outcome
  nobody knows, a report with invalid `Telemetry` (`checkTelemetry`: finite
  non-negative counters, `Mode <= 40`, `Model.ID/Label <= 200`, `Effort <= 32`,
  `Rounds <= 100`), or a publishable report with `keep_outputs` set, which would
  otherwise fail every pass. Items are mode 600.
- **`Lock`,** when set, makes the operations of every `Dir` sharing it run
  one at a time: `agy-orchestrator serve` shares one when running
  `--shared-user` or `--worker-socket`, and `agy-worker serve` sets one across
  its concurrent worker slots.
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
| `POST /v1/attachment/<claim>/<name>` | streams a validated read-only hydrated attachment for the live claim from `<ContextRoot>/<lower(record-id)>/attachments/<name>` |
| `POST /v1/mirror/<claim>` | streams a read-only `git bundle` of the claimed task's pinned commits (built via `Server.PrepareMirror`) with reachable shallow boundary SHAs in `X-Agy-Shallow` (`ShallowHeader`), so two-user `agent-runner` stays token-free, SSH-free, and shallow |

- **The socket:** mode 660 in a group just for the two users, in a
  directory `ListenUnix` makes for it: owned by the orchestrator's user, mode
  750 in the group, in an existing directory that only root, this user, or
  a sticky bit governs, such as `/Users/Shared`. So only the group may
  connect, and nobody can put another socket in its place.
  - A group every user is in (`staff`, `everyone`, `admin`, `wheel`, `users`,
    `localaccounts`, `root`), or the user's own primary group, is refused;
    `safeAncestors` walks every parent to `/` verifying ownership and no
    group/world-writable non-sticky directories, and `intoGroup` uses
    `O_NOFOLLOW|O_DIRECTORY` + `f.Chown`/`f.Chmod` to prevent TOCTOU swaps.
  - An existing directory is used only if it is already exactly that, so
    pointing the socket at another directory changes nothing about it.
  - A stale socket of this user's is replaced; anything else in its place
    is refused.
- **What a request may cost:** the claim, in the path, is checked before the
  body is read; one report is taken at a time; at most 16 connections
  (`2 * MaxConcurrency`) are open at once so up to 8 split-user worker slots
  polling `Cancelled`, `Claim` and `Finish` do not contend on connection
  limits, each closed after its answer, with read and idle timeouts.
  Every refusal is logged.
- **A report:**
  - It must name the claimed task, with an outcome the orchestrator knows.
    The task is the one the claim's own name says, and the claim must be
    live.
  - It brings at most four core files (`result.json`, the patch it names, the
    latest review log from the newest round with a non-empty review log, and
    the end of the last round's failing check's log—or on a non-publishable run
    where no check failed, the end of that round's `logs/agent-<N>.steps.log`)
    plus up to ten optional `verify/*` or `repro/*` verification/reproduction
    files (`verification.json`, `repro.json`, screenshots, and flows, each
    capped at `4 MiB`, sharing the `maxVerifyFiles` = `10` allowance for at most
    `14` files total, keeping larger MP4 recordings local) for the
    [page](/modules/page.md) and `show`. The four core files are capped at
    `1 MiB`, `16 MiB`, `8 MiB`, and `64 KiB` respectively (and `POST /v1/finish`
    rejects unknown JSON fields).
    A check, step, verify, or repro file goes only under a name a report may
    carry. Names are plain and lowercase, so two can't be one file on macOS.
  - A non-publishable report with no files on a resumed claim (`Task.Resume`)
    may set `keep_outputs` (`Done.KeepOutputs`) when the worker ended without
    writing a replacement checkpoint, and every completed report with spent
    telemetry may carry bounded `telemetry` (`Done.Telemetry`: `Issued`, `Mode`,
    `Model`, `Rounds`, `Tokens`, `Usage`, `Reviews`, `ReviewFixed`,
    `ReviewStats`, phase seconds, and `FinishedAt`, validated for non-negative
    finite values and length caps by `Dir.Results` and `Server.check`), which
    `Remote.Finish`
    preserves even if reading outputs fails; `Server` rejects `keep_outputs` on a
    publishable outcome, alongside any files, or on a non-resumed claim, and
    when valid skips replacing `<outputs>/<task>/out/` so the orchestrator's
    saved checkpoint stays intact while `Orchestrator.count` retains the
    attempt's spent telemetry via `LatestAttemptResult` or `Done.Telemetry`
    instead of re-counting the preserved `out/result.json`
    ([orchestrate](/workflows/orchestrate.md)).
  - A report sent again after its answer was lost is taken as done. A
    worker that can't read its own files sends the report without them, as
    a failure, so the claim still closes.
- **Where the files go:** `Server.keep` replaces only
  `<outputs>/<task>/out/` (preserving `<outputs>/<task>/attempts/`), writing the
  report's files mode 600 in a directory of the orchestrator's own, which is
  where publishing reads the worker's outputs, and the page what a run left.
  When `Server.ContextRoot` is set, `POST /v1/attachment/<claim>/<name>` verifies
  that `<name>` appears in the live claim's `Task.Context.Attachments`
  (non-skipped, valid SHA-256, `Size >= 0`), opens `<ContextRoot>/<lower(record-id)>/attachments`
  via `os.OpenRoot`, checks `Lstat` regular-file mode (`<= 500 MiB`), opens
  `O_RDONLY|O_NONBLOCK` verifying `os.SameFile`, and streams exact `io.CopyN`
  bytes to the claiming worker via `Remote.FetchAttachment` (which defaults to
  `50 MiB` max and writes atomically `0600`).
  When `Server.PrepareMirror` is set (keeping `queue` free of `os/exec` via an
  injected callback), `POST /v1/mirror/<claim>` verifies the live claim has a
  non-empty `Task.MirrorKey`, bounds copy-lock waiting and temporary
  `git bundle` creation under its own preparation context (`3m`) separately
  from response transfer before resetting a fresh finite write deadline (`2m`)
  via `http.ResponseController`, builds a bundle of only that task's pinned
  commits (`BaseSHA`, optional `SeedBaseSHA`, `PR.HeadSHA`, optional
  `PR.BaseSHA`), sends reachable shallow boundary SHAs in `X-Agy-Shallow`, and
  streams the bundle (capped at `512 MiB`) to `Remote.FetchMirror` before
  deleting the temporary file.
  Once `Queue.Finish` accepts a non-`keep_outputs` report with a non-empty
  `result.json`, the server atomically archives that `result.json` (the last
  entry, matching `keep`) and any `logs/*` and `verify/*` files under
  `<outputs>/<task>/attempts/<seq>/` (mode 600) and prunes older pass archives
  beyond `10` (`maxArchivedPasses`). It never reads a path the worker's user
  controls.
- **The worker's side:** it reads its files as regular files, from within
  the task's output directory, serializing `Finish` across slots in one worker
  process (`Remote.Lock`) and backing off briefly on `503` when another slot's
  report is being taken. That file reading is hygiene, not a boundary: the
  worker's user owns the directory and could write anything there, which is
  why the orchestrator trusts none of it and publishing re-verifies it all.
- **When the orchestrator restarts,** as it does when the owner runs
  `approve` or `retry`, the worker waits for the socket, about ten minutes
  at most, and tries a report again for a minute. A refusal isn't tried
  again: the worker logs it and moves on. A claim whose answer was lost may
  have gone through, so once no sibling slot holds an active claim (`active ==
  0`), the worker puts any back before it claims again.
