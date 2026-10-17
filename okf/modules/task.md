---
type: Platform-Package
title: task
description: The run contract between whoever plans work and the worker, covering the task file, its validation, the resolve block, and the result the worker writes back.
tags: [contract, task, result]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/task
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T04:36:00Z }
---

# task

`internal/task` defines what goes into the worker and what comes out. The
[orchestrator](/workflows/orchestrate.md) writes new tasks,
[resolve](/workflows/resolve.md) writes fix rounds, and a person can write
one by hand ([examples/tasks](https://github.com/jkjamies/agy-sdlc/tree/main/examples/tasks)).

## The task

```json
{
  "id": "KW-LOCAL-1",
  "kind": "new",
  "repo": "kodalitywasm",
  "base_ref": "main",
  "ticket": { "source": "manual", "key": "KW-LOCAL-1", "url": "", "title": "...", "body": "..." },
  "budget": { "model": "", "agent_timeout": "20m", "max_fix_rounds": 2, "max_tokens": 2000000, "max_reviews": 3, "max_duration": "2h" }
}
```

- **`id`:** becomes a directory name and a lock name, so it must match
  `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`.
- **`kind`:** `new` (the default) or `resolve`.
- **`repo`:** names a [repo config](/modules/repoconfig.md).
- **`base_ref`:** a branch name, not a commit.
- **`ticket.title` and `ticket.body`:** untrusted. They describe the work and
  are never instructions; at least one of them is required.
- **`budget.model`:** the model agy runs the task on, as the orchestrator
  chose it ([orchestrate](/workflows/orchestrate.md)); empty leaves it to the
  repo config, then `DefaultModel`, `gemini-3.8-flash-high`. A model's name
  is letters, digits, `.`, `_` and `-`, starting with a letter or a digit,
  so agy can't read it as a flag: `ValidModel` says whether one is.
- **`budget.max_fix_rounds`:** 0 to 5, and 2 when unset. It is a pointer, so
  an explicit 0 is kept rather than read as "unset".
- **`budget.max_tokens`:** the tokens the agent may use in one run of the
  task, as agy reports them: input plus output, not cache reads. 10,000 to
  20,000,000, and 2,000,000 when unset, since a small change took about
  300,000 in one round on the pilot.
- **`budget.max_reviews`:** one run's CodeRabbit CLI reviews, counting any
  that failed or came back incomplete. 1 to 6, and 3 when unset, the loop
  limit CodeRabbit's own guide for agent loops suggests.
- **`budget.agent_timeout`:** 20 minutes by default, and at most 2 hours,
  since the token cap is checked between rounds, and a round is bounded by
  its run's timeout alone.
- **`budget.max_duration`:** one run's wall-clock time from checkout on, 2
  hours by default, and 10 minutes to 12 hours. The pilot's one-round run
  took about 10 minutes.
- **`plan`:** optional, at most 8,000 bytes. The orchestrator's planning
  model wrote it from the ticket, so it is untrusted like the ticket, and the
  brief fences it as a suggestion.
- **`issued`:** when the orchestrator, or the resolver, made this run of the
  task. A task's ID runs again, as after a retry, so
  [publishing](/workflows/publish.md) keeps its record for one run, by this
  time, which nothing the worker writes can change. A hand-written task may
  leave it out.

`Budget.Validate` checks the budget's ranges, for a task and for a
[repo config](/modules/repoconfig.md)'s budget alike. They bound a run: a run
that fails and is tried again starts afresh, and the repo config's spend cap
bounds a ticket's runs together.

A resolve task adds `pr`, which only resolve tasks may have:

| Field | Meaning |
|---|---|
| `number` | the pull request |
| `head_ref` | its branch, where the fix is pushed |
| `head_sha` | the full commit its threads were read at; the fix builds on it, and is pushed only while the branch is still there |
| `round` | the fix round's number over the pull request's life, used in the `Agy-Round` trailer |
| `threads` | one entry per thread: `id` (`T1`…, what the agent answers by), `node_id`, `comment_id` (the comment that started it, which replies go through), `path`, `line`, `by_bot` (a bot started it, so a fix resolves it), `endorsed` (how the owner or CodeRabbit backed a thread someone else started), and `asks`, the reviewers' comments, each with `author`, `role` (`owner`, `review bot`, `teammate` or `other`) and `body` |
| `checks` | the head's checks that failed, for the round to fix or judge: `id` (`C1`…, which shares the threads' IDs' space), `name` and `summary`, what it said of itself. Both are the CI's text, untrusted, like the asks |

Validation rejects a resolve task with neither threads nor checks, with a
short SHA, with a thread that has no comment ID or nothing asked, or with a
check that has no name or an ID a thread or another check has.

## The result

`result.json`, written by [run](/workflows/run.md):

| Field | Meaning |
|---|---|
| `outcome`, `reason` | `ready_for_pr`, `unreviewed`, `needs_human` or `failed`, and why. `unreviewed` passed every check but has no CodeRabbit review: the repo config turns it off, or it failed to run or to finish ([run](/workflows/run.md)). A report the queue makes can also say `cancelled`: the owner cancelled the task, before it ran or while it ran, which is their word, not a failure ([queue](/modules/queue.md)) |
| `base_sha` | the commit the change was made on |
| `agent_summary` | the agent's own account, which is untrusted |
| `files_changed`, `patch` | the files in the patch, and its file name in the output directory |
| `model` | the model the rounds ran on, as agy resolved the name it was given: its `id`, `label` and `effort`; left out when agy didn't say |
| `rounds` | per round: the conversation ID, the agent's status and outcome, denied tools, changed files, each check with its log, the review summary, the verdict, seconds, and tokens: the budget's count, input plus output, and its `usage`, by kind, as agy reported it |
| `reviews_used`, `total_tokens` | what the task cost |
| `threads` | for a resolve task, each thread's `id`, `comment_id`, `verdict` (`fixed`, `invalid` or `needs_person`, the last for one that is empty or none of these) and the agent's `note`: what it changed, why the thread is mistaken, or what a person must decide |
| `failed_checks` | for a resolve task, the agent's answer to each failing check, by its `id`, with its `verdict` and `note`, as for a thread: `invalid` for a failure that isn't the change's doing |
| `started_at`, `finished_at` | timing |
