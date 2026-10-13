---
type: Workflow
title: orchestrate
description: How the orchestrator moves a ticket to a merged pull request, a durable state machine over the task table that finds tickets, hands tasks to the worker, publishes, links and runs review rounds.
tags: [orchestrator, state-machine, tickets, queue]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/orchestrator
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T22:46:00Z }
---

# orchestrate

```sh
agy-orchestrator tick               # one pass
agy-orchestrator serve [--every 2m] # a pass every interval, until stopped
agy-orchestrator list               # the task table
agy-orchestrator retry --id KW-12   # start a stopped record over
agy-worker serve [--queue DIR]      # the worker side, as its own user
```

The orchestrator decides when work starts and moves it along. It holds the
GitHub App's key and never runs agent-written code. The worker runs that,
taking tasks from the queue as a user that can't read the key
([Security](/standards/security.md)).

## A pass

Each `tick` does three things, and a failure in one record doesn't stop the
others:

1. **Intake.** Every [ticket source](/modules/tickets.md) lists what
   qualifies now: open, assigned to the owner, and labeled `AGY`, matched
   without regard to case. A ticket without a record gets one, in state
   `found`. Records are keyed by the ticket (a Jira key as it is, or a GitHub
   issue's owner, repo and number), so a ticket never starts twice.
2. **Results.** Each report the worker left in the [queue](/modules/queue.md)
   moves its record on, and is then removed.
3. **Steps.** Every record that isn't finished takes at most one step.

Each step is saved before the next begins, and each is safe to repeat. A
restart, or a pass that stops halfway, resumes where it was.

## The states

| State | What happens next |
|---|---|
| `found` | The ticket is read again, and must still qualify, then triaged. Triage can decline it with a note on the ticket (`declined`) |
| `triaged` | A plan is written, when a planner is configured |
| `planned` | Work that needs the owner's approval gets a note asking for `/approve` (`approval`); anything else becomes a [task](/modules/task.md) in the queue (`queued`) |
| `approval` | Once approved, the task is queued |
| `queued` | The worker runs it. A task that left the queue without a result is queued again |
| `verified` | The change is [published](/workflows/publish.md): the pull request opens, and is linked on the ticket |
| `published` | Each pass reads the pull request. Merged or closed ends the record; review that [resolve](/workflows/resolve.md) plans a round for becomes a fix task (`fixing`) |
| `fixing` | The worker runs the fix round, which is then published like the first change |
| `waiting` | A person has it. With a pull request, the owner's next review starts a round again; without one, only `retry` restarts it |
| `merged`, `closed`, `declined` | Finished. The record stays, so the ticket never starts again |

Worker outcomes:

| Outcome | A new task | A fix round |
|---|---|---|
| `ready_for_pr` | `verified` | `verified` |
| `needs_human` | a note on the ticket, then `waiting` | `verified`, so publishing hands the pull request to the owner with the agent's notes |
| `failed` | queued again, up to `max_attempts` (3), then a note and `waiting` | `published`, so the next plan counts the failure and hands off after 3 |

*Why `retry` is explicit:* a ticket's update time can't tell the owner's
edit from the agent's own comment, so restarting on a change could loop.

## The worker side

`agy-worker serve` takes the oldest task, runs it exactly as
[run](/workflows/run.md) does, behind the same key guard and locks, and
reports the outcome. Before its first claim, it puts back any task a previous
worker claimed but never finished. An interrupted task goes back the same
way.

## What it holds

| Thing | Where |
|---|---|
| The task table | `<state>/table/`, one [record](/modules/store.md) per ticket, with every state change and its reason |
| The queue | `~/.agy-sdlc/queue/`, holding `pending/`, `claimed/` and `done/` |
| Its config | `~/.agy-sdlc/orchestrator.json` ([Machine setup](/tooling/machine-setup.md)) |
| A lock | `orchestrator`, so only one runs |

Triage and planning take every ticket as workable and write no plan until a
model is configured. The design for those steps is in
[Target architecture](/orientation/target-architecture.md).
