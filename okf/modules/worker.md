---
type: Package
title: worker
description: The loop that runs tasks from the queue across bounded isolated slots, each as run runs it, shared by agy-worker serve and by agy-orchestrator serve --shared-user, covering its locks, its reports and how it stops.
tags: [worker, queue, loop, locks]
resource: internal/worker/worker
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# worker

`internal/worker/worker` runs tasks on this machine across bounded, isolated execution
slots (`DefaultConcurrency = 3`, `MaxConcurrency = 8`). Two commands run its
loop:
- `agy-worker serve`, a program of its own: as `agent-runner`, reaching the
  queue through the orchestrator's socket ([queue](/modules/queue.md)), or
  as the owner with `--shared-user`;
- `agy-orchestrator serve --shared-user`, in the orchestrator's own process,
  on a single-user machine ([orchestrate](/workflows/orchestrate.md)).

`agy-worker run` runs one task by hand through the same `Execute`. The loop
is a package of its own because no package may import a command
([Architecture tests](/tooling/architecture-tests.md)).

## API

- **`Execute(ctx, task, config)`** runs one task with agy and the
  CodeRabbit CLI. It claims a numbered agent slot (`agent-1` .. `agent-<N>`)
  without waiting via `lock.AcquireSlot(locks, "agent", max(Concurrency,
  MaxConcurrency))` ([lock](/modules/lock.md)), isolates the task's checkout
  under `<work>/slot-<slot>/<task-id>` (verifying `<work>/slot-<slot>` is a
  real directory, while keeping `<state>/<task-id>` under the per-task
  `task-<id>` lock), writes a slot-private report schema
  `<state>/schemas/slot-<slot>-<schema>.json`, unconditionally stages a
  task-scoped read-only `/tmp/agy-diff-*` directory via `run.MakeDiffDir` and a
  task-scoped read-only `/tmp/agy-logs-*` directory via
  `run.MakeLogDir` on every task (removing both on exit), passes session-scoped
  `agy.SlotSettingsForMode(w.Sandbox, ...)` (`--settings`, scoping `write_file` to
  `<work>/slot-<slot>/<lower(task.ID)>` without trailing slashes, granting
  `TreeCommandRules()` only when `w.Sandbox` is true and setting
  `run.Deps.UnsandboxedAgent = !w.Sandbox` otherwise, and including
  any `Worker.ReadOnlyDirs`, any staged `/tmp/agy-ctx-*` attachment directory
  (`0700` dir, `0400` SHA-256-verified files fetched via `AttachmentQueue` or
  `Worker.AttachmentFetcher`; if neither is configured when attachments are
  present, `stageContextDir` degrades softly by appending a warning to
  `t.Context.Warnings` rather than failing the task) forwarded to
  `run.Deps.ContextDir`, the log staging directory forwarded to
  `run.Deps.LogDir`, an optional task-scoped `/tmp/agy-verify-*` read-only
  directory created via `run.MakeVerifyDir` when `cfg.UIVerify.Enabled()`
  (forwarded to `run.Deps.VerifyStageDir`, alongside `Worker.VerifierConfig`
  reloaded per task—failing the task if the config cannot be read—or static
  `Worker.Verifier` as `run.Deps.VerifierConfig`), and the diff staging directory forwarded to
  `run.Deps.DiffDir` and `run.Deps.ReadOnlyDirs`) on `agy.Runner`
  ([agy](/modules/agy.md)),
  and picks the model: the task's budget's, which the orchestrator chose for
  it, else the repo config's, else `task.DefaultModel`, `gemini-helium-high`.
  It clones through the copy of the repo kept in `<state>/copies/`, waiting on
  `copy-<name>` so concurrent slots serialize around the bare-mirror fetch
  ([gitx](/modules/gitx.md)). When the queued task carries a pinned HTTPS
  `MirrorKey` (`mirror.go`), `configureMirrorDeps` keeps the worker 100%
  token-free and SSH-free: in `--shared-user` mode it wires `Clone`,
  `PrepareMerge`, `PrepareSeedMerge`, and `EnsureCommit` strictly offline
  against `<state>/copies/<mirror_key>.git` over `file://`; in two-user
  `--connect` mode (`MirrorQueue.FetchMirror`) it streams the claimed task's
  git bundle and `X-Agy-Shallow` boundary SHAs from `POST /v1/mirror/<claim>`
  ([queue](/modules/queue.md)), unpacks it into a scratch bare directory under
  `<state>/tmp/` via `gitx.UnpackBundle`, and runs all clones and merges
  offline from that directory (verifying `HEAD == BaseSHA` or `PR.HeadSHA`).
  Tasks without `MirrorKey` (explicit `git@...`/`ssh://...` overrides or
  standalone `agy-worker run`) continue to use `Copies.Clone`. For a repo that sets `sandbox_checks`, it builds
  the Seatbelt sandbox for that slot (`sandboxForSlot`), denying `Secrets`,
  what `MoreSecrets` names as the task starts, `<state>/plans`, every sibling
  `<work>/slot-<j>` (`j != slot`), and the home folder's secrets while keeping
  `<state>/<task-id>/git` readable so `git` and Go VCS stamping inside checks
  continue to work ([seatbelt](/modules/seatbelt.md)). An error from
  `MoreSecrets` fails the task, rather than sandbox it without them. Then
  [run](/modules/run.md) does the rest. When `cfg.EffectiveReviewProvider()` is
  `"agy"`, `reviewAgentWithDirs` (`review_agent.go`) builds a separate read-only
  `agy.Runner` using `agy.ReadOnlySlotSettings`, `slot-<slot>-agy-review.json`
  (`agy.ReviewSchema`), and `cmp.Or(t.ReviewModel, task.DefaultReviewModel)` on
  `run.Deps.ReviewAgent` instead of wiring the CodeRabbit CLI; otherwise the
  CodeRabbit CLI gets 40 minutes a review, with its updates switched off. The
  caller holds the task's lock.
- **`StopSignals()`** are the signals both commands stop on: Ctrl-C,
  SIGTERM, and SIGHUP, as a closing terminal sends, unless it is ignored,
  as under nohup. Left to its default, SIGHUP would end a command at once,
  and the task's programs would run on outside every lock.
- **`Lock()`** takes the `worker` lock in the state root
  ([lock](/modules/lock.md)). Both commands take it before they serve, so
  with the default directories `agy-worker serve` and
  `agy-orchestrator serve --shared-user` never take tasks from one queue at
  once, and the tasks claimed in it are this worker's to put back.
- **`Serve(ctx, queue)`** runs `min(max(Concurrency, 1), MaxConcurrency)`
  worker goroutines sharing a thread-safe `claimer` (synchronizing `Logf` and
  `Reported` callbacks when more than one goroutine runs, and attaching a
  `sync.Mutex` to a `Local` queue if `Dir.Lock` is nil):
  1. before any goroutine starts, it puts back whatever is claimed, which
     belonged to a worker that died; and when `!KeepCheckout`, it sweeps stale
     checkouts that crashed runs left in both `<work>` and real directories
     `<work>/slot-1` .. `<work>/slot-<slots>`. Only a folder whose name a task
     ID can have (excluding top-level `slot-1` .. `slot-<slots>`), whose task's
     state the state root keeps, and whose `task-<id>` lock can be taken without
     waiting and held through removal (skipping any active `agy-worker run`) is
     cleared, so a work root pointed somewhere else loses nothing; a link is
     never followed, and checkouts kept for debugging stay;
  2. each goroutine claims the oldest task through `claimer`, wakes an idle
     sibling goroutine when a claim succeeds in case more tasks are queued,
     runs the task, and reports the outcome before releasing its active-claim
     count;
  3. on an empty queue, idle goroutines wait `Idle`, 30 seconds by default, or
     until `Wake` (or a sibling's claim wakeup) fires, as the orchestrator's
     passes make it.
- **The queue** is `Local`, the directory itself, when the worker runs as
  the orchestrator's user, or `queue.Remote`, the orchestrator's socket,
  when it doesn't.

## A task from the queue

- **Checked before it runs.** A queue item skips the task file's loader, so
  the worker applies the loader's defaults and validates the task and its
  embedded `repo_config`. A task that can't start is reported `failed`, like
  any other.
- **Its outputs are this run's.** Under the task's lock, the worker removes
  what an earlier run of the task left in its output directory unless
  `t.Resume` is true (when `run.Execute` first loads the saved checkpoint from
  `<state>/<task>/out` before clearing `<state>/<task>`), and keeps the report's
  output path empty when `execute` returns an error or preserves the prior
  checkpoint (`Result.KeptCheckpoint` or a `saved patch unavailable:` rejection)
  so a run that fails before it writes a fresh result sends nothing older over a
  remote worker socket. For a resumed task (`t.Resume`)
  with an empty output path (including a mid-run cancellation before a
  replacement checkpoint is written), the worker sets `Done.KeepOutputs` so the
  remote queue server preserves the orchestrator's saved checkpoint without
  shipping stale worker files ([queue](/modules/queue.md)).
- **Cancelled while it runs.** Every 5 seconds the worker asks its queue
  whether the owner cancelled the task, through the socket for a worker of
  its own user, which marks its claim alive too
  ([queue](/modules/queue.md)). A cancelled run stops as stopping does,
  its agent and checks with it, and is reported `cancelled`, with the
  outputs it left (or `KeepOutputs` when a resumed task wrote no replacement
  outputs), not as the failure stopping it looks like.
- **The report** carries the outcome, the reason, `KeepOutputs` when a
  resumed task leaves no replacement outputs, bounded `Done.Telemetry`
  (constructed by `telemetryFromResult` with `Issued`, `Mode`, `Model`,
  `Rounds`, `Tokens`, `Usage`, `Reviews`, `ReviewFixed`, `ReviewStats`,
  `AgentSeconds`, `CheckSeconds`, `ReviewSeconds`, and `FinishedAt` so remote
  and rolled-back workers still deliver spend telemetry), and through the socket
  the files publishing reads ([queue](/modules/queue.md)). `Reported` hears
  of each report the queue took: `agy-worker serve` prints it, and the
  orchestrator logs it and starts a pass sooner to collect it.

## When something fails

- **Claiming:** a claim that fails is tried again after `Idle`, and 20
  failures in a row stop `Serve`, about ten minutes at the default. A claim
  whose answer was lost may have gone through, so `claimer` puts claimed items
  back (`Requeue`) before the next claim only when `active == 0`—deferring the
  sweep while any sibling slot holds an in-flight task or report so a sibling's
  claim is never requeued underneath it.
- **Starting:** putting back what was claimed waits out an orchestrator
  that is restarting, for the same 20 tries.
- **Reporting:** a report is tried 6 times, 10 seconds apart, since the
  socket goes away while the orchestrator restarts, and a lost report means
  running the whole task again. A refusal isn't tried again: the worker
  logs it and moves on. It is the orchestrator's answer over the socket,
  or the local queue's, `queue.ErrNotClaimed`, when the claim was put back
  meanwhile, as another worker's start puts claims back.
- **Stopping:** once its context ends, `Serve` stops the task it is
  running, whose programs are killed with their process groups
  ([proc](/modules/proc.md)), and returns without a report. The task stays
  claimed, and the next `Serve` puts it back to start over. One claimed 3
  times without a report is reported `failed` by the queue itself, so a
  task that keeps being stopped can't run forever.

The worker trusts nothing the agent says, and nothing it reports is
trusted: a report moves only the record waiting for it, and publishing
re-verifies the rest ([Security](/standards/security.md)).
