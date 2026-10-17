---
type: Platform-Package
title: worker
description: The loop that runs tasks from the queue one at a time, each as run runs it, shared by agy-worker serve and by agy-orchestrator serve --shared-user, covering its locks, its reports and how it stops.
tags: [worker, queue, loop, locks]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/worker
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T16:19:00Z }
---

# worker

`internal/worker` runs tasks on this machine. Two commands run its loop:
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
  CodeRabbit CLI. It takes the machine-wide `agent` lock, writes agy's
  report schema for the task's kind to `<state>/schemas/`, and picks the
  model: the task's budget's, which the orchestrator chose for it, else the
  repo config's, else `task.DefaultModel`, `gemini-3.8-flash-high`. It clones through the copy of the repo kept in
  `<state>/copies/` ([gitx](/modules/gitx.md)). For a repo that sets
  `sandbox_checks`, it builds the Seatbelt sandbox, denied `Secrets` and
  what `MoreSecrets` names as the task starts, as well as the home folder's
  ([seatbelt](/modules/seatbelt.md)), where `sandbox-exec` is to be had. An
  error from `MoreSecrets` fails the task, rather than sandbox it without
  them. Then [run](/modules/run.md) does the rest. The
  CodeRabbit CLI gets 40 minutes a review, with its updates switched off.
  The caller holds the task's lock.
- **`StopSignals()`** are the signals both commands stop on: Ctrl-C,
  SIGTERM, and SIGHUP, as a closing terminal sends, unless it is ignored,
  as under nohup. Left to its default, SIGHUP would end a command at once,
  and the task's programs would run on outside every lock.
- **`Lock()`** takes the `worker` lock in the state root
  ([lock](/modules/lock.md)). Both commands take it before they serve, so
  with the default directories `agy-worker serve` and
  `agy-orchestrator serve --shared-user` never take tasks from one queue at
  once, and the tasks claimed in it are this worker's to put back.
- **`Serve(ctx, queue)`** works through the queue one task at a time:
  1. it puts back whatever is claimed, which belonged to a worker that died;
     and with nothing running yet, it clears the checkouts in the work root
     that crashed runs left, since a run clears its own, about the repo's
     size each. Only a folder whose name a task ID can have, and whose
     task's state the state root keeps, is cleared, so a work root pointed
     somewhere else loses nothing; a link is never followed, and checkouts
     kept for debugging stay;
  2. it claims the oldest task, runs it, and reports the outcome;
  3. on an empty queue, it waits `Idle`, 30 seconds by default, or until
     `Wake` fires, as the orchestrator's passes make it.
- **The queue** is `Local`, the directory itself, when the worker runs as
  the orchestrator's user, or `queue.Remote`, the orchestrator's socket,
  when it doesn't.

## A task from the queue

- **Checked before it runs.** A queue item skips the task file's loader, so
  the worker applies the loader's defaults, validates it and loads its repo
  config. A task that can't start is reported `failed`, like any other.
- **Its outputs are this run's.** Under the task's lock, the worker removes
  what an earlier run of the task left in its output directory, so a run
  that fails before it writes a result sends nothing older with its report.
- **Cancelled while it runs.** Every 5 seconds the worker asks its queue
  whether the owner cancelled the task, through the socket for a worker of
  its own user, which marks its claim alive too
  ([queue](/modules/queue.md)). A cancelled run stops as stopping does,
  its agent and checks with it, and is reported `cancelled`, with the
  outputs it left, not as the failure stopping it looks like.
- **The report** carries the outcome and the reason, and through the socket
  the files publishing reads ([queue](/modules/queue.md)). `Reported` hears
  of each report the queue took: `agy-worker serve` prints it, and the
  orchestrator logs it and starts a pass sooner to collect it.

## When something fails

- **Claiming:** a claim that fails is tried again after `Idle`, and 20
  failures in a row stop `Serve`, about ten minutes at the default. A claim
  whose answer was lost may have gone through, so the next claim first puts
  back any: the worker holds no other claim then.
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
