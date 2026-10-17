---
type: Platform-Package
title: flow
description: What the commands do on GitHub, as functions the CLI and the orchestrator share, covering Publish, PlanRound and a pull request's state.
tags: [publisher, resolver, shared]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/flow
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T23:06:00Z }
---

# flow

`internal/flow` holds the GitHub-side work, so that the `agy-worker`
commands and the [orchestrator](/workflows/orchestrate.md) run the same code.

| Function | Does | Described in |
|---|---|---|
| `Publish(ctx, appConfig, task, repoConfig, dirs)` | puts a result on GitHub, step by step, recording each step in the publisher's own state. A record is for one run, named by when its task was issued, and another run's starts over, done or not. A finished record returns `ErrAlreadyPublished` along with itself, which the orchestrator takes as success after a crash. An unreviewed result is published too, held and handed to the owner, and `Published.Unreviewed` says why | [publish](/workflows/publish.md) |
| `PlanRound(ctx, appConfig, repoConfig, dirs, number)` | decides on a pull request's review, and writes a fix round's task file, hands the pull request off, or makes a draft ready and asks the repository's reviewers, or asks CodeRabbit to review a draft's head. It records when it first saw each head. It returns a `Plan` with the decision, the task, `HandedOff`, `Promoted` or `Asked`, and the reason | [resolve](/workflows/resolve.md) |
| `State(ctx, appConfig, repoConfig, number)` | whether a pull request is open, merged or closed | |
| `HandOff(ctx, appConfig, repoConfig, dirs, number, why)` | labels a pull request for the owner, assigns it to them, takes the draft the agent opened out of draft, unless it is held, and says why | |

`Dirs` names two places:
- **`Outputs`**, the worker's state root, holding its results, patches and
  logs. It is only read, and nothing in it is trusted. `Dirs.Result(id)`
  reads one task's result, refusing one that names another task, so the
  orchestrator can count what its run used. `Dirs.Left(id)` reads what a
  task's last run left, for the [page](/modules/page.md) and `show`. It
  reads only regular files inside the task's own outputs, opened through
  an `os.Root`, never a link, and the files the result names only by
  their base names. It cuts each part to a size, a log and the patch at a
  line's end, and withholds whole a part that looks like it holds a
  credential. `Dirs.Prune(rec)` clears what a finished record's tasks
  left, for the orchestrator's pruning ([orchestrate](/workflows/orchestrate.md)):
  each task's state and outputs, the publisher's records and planned
  rounds, and the pull request's resolver record. It finds the tasks by the
  record, its kept runs, and the names its pull request's rounds leave,
  touches only names a task ID can have, under roots that must be
  absolute, and removes a link rather than follow it.
- **`Own`**, the publisher's state: its records, planned rounds, locks and
  scratch clones, and for each pull request (`prs/`) when it first saw the
  head, when it asked CodeRabbit to review that head, any handoff it
  hasn't finished, and whether it holds a change no CodeRabbit review
  covers. That last is set when such a change goes up, and never cleared:
  it keeps a draft one, for the owner to make ready.

`PlanRound`'s errors from acting on GitHub wrap `ErrActing`, so the
orchestrator counts those toward a handoff and simply retries a failed
read. Every call acts as the owner, with their login, renewed when it is
due ([app](/modules/app.md)).

On a single-user pilot they can share a root. In production `Own` belongs to
a user the worker can't write as. Every file the package writes is created
fresh under a random name and renamed into place, so a link planted where a
fixed temporary name would go can't redirect it.

Each takes the locks its command used to take: the task's lock for
`Publish`, and the pull request's then the task's for `PlanRound`. Callers
don't need to know them.
