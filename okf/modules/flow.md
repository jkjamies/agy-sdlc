---
type: Platform-Package
title: flow
description: What the commands do on GitHub, as functions the CLI and the orchestrator share, covering Publish, PlanRound and a pull request's state.
tags: [publisher, resolver, shared]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/flow
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T18:04:00Z }
---

# flow

`internal/flow` holds the GitHub-side work, so that the `agy-worker`
commands and the [orchestrator](/workflows/orchestrate.md) run the same code.

| Function | Does | Described in |
|---|---|---|
| `Publish(ctx, appConfig, task, repoConfig, dirs)` | puts a result on GitHub, step by step, recording each step in the publisher's own state. A record is for one run, named by when its task was issued: another run starts it over, done or not, and one from before records named their run is taken as this run's. A finished record returns `ErrAlreadyPublished` along with itself, which the orchestrator takes as success after a crash | [publish](/workflows/publish.md) |
| `PlanRound(ctx, appConfig, repoConfig, dirs, number)` | decides on a pull request's review, and writes a fix round's task file, hands the pull request off, or makes a draft ready and asks the owner to review it, or asks CodeRabbit to review a draft's head. It records when it first saw each head. It returns a `Plan` with the decision, the task, `HandedOff`, `Promoted` or `Asked`, and the reason | [resolve](/workflows/resolve.md) |
| `State(ctx, appConfig, repoConfig, number)` | whether a pull request is open, merged or closed, read with a token for Pull requests read alone | |
| `HandOff(ctx, appConfig, repoConfig, number, why)` | labels a pull request for the owner, assigns it to them, takes the draft the agent opened out of draft, and says why | |

`Dirs` names two places:
- **`Outputs`**, the worker's state root, holding its results, patches and
  logs. It is only read, and nothing in it is trusted. `Dirs.Result(id)`
  reads one task's result, refusing one that names another task, so the
  orchestrator can count what its run used.
- **`Own`**, the publisher's state: its records, planned rounds, locks and
  scratch clones, and for each pull request (`prs/`) when it first saw the
  head, when it asked CodeRabbit to review that head, and any handoff it
  hasn't finished.

`PlanRound`'s errors from acting on GitHub wrap `ErrActing`, so the
orchestrator counts those toward a handoff and simply retries a failed
read. Making a draft ready takes a token with Contents write, which GitHub
requires; it is minted for that step alone, through a `publish.Readier`.

On a single-user pilot they can share a root. In production `Own` belongs to
a user the worker can't write as. Every file the package writes is created
fresh under a random name and renamed into place, so a link planted where a
fixed temporary name would go can't redirect it.

Each takes the locks its command used to take: the task's lock for
`Publish`, and the pull request's then the task's for `PlanRound`. Callers
don't need to know them.
