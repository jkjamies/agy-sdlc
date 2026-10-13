---
type: Platform-Package
title: flow
description: What the commands do on GitHub, as functions the CLI and the orchestrator share, covering Publish, PlanRound and a pull request's state.
tags: [publisher, resolver, shared]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/flow
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T22:47:00Z }
---

# flow

`internal/flow` holds the GitHub-side work, so that the `agy-worker`
commands and the [orchestrator](/workflows/orchestrate.md) run the same code.

| Function | Does | Described in |
|---|---|---|
| `Publish(ctx, appConfig, task, repoConfig, layout)` | puts a result on GitHub, step by step, with `published.json` recording each step. A finished record returns `ErrAlreadyPublished` along with itself, which the orchestrator takes as success after a crash | [publish](/workflows/publish.md) |
| `PlanRound(ctx, appConfig, repoConfig, layout, number)` | decides on a pull request's review, and writes a fix round's task file or hands the pull request off. It returns a `Plan` with the decision, the task and the reason | [resolve](/workflows/resolve.md) |
| `State(ctx, appConfig, repoConfig, number)` | whether a pull request is open, merged or closed | |

Each takes the locks its command used to take: the task's lock for
`Publish`, and the pull request's then the task's for `PlanRound`. Callers
don't need to know them.
