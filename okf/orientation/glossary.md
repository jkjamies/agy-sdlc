---
type: Reference
title: Glossary
description: The vocabulary used across the bundle, from task and round to lease, handoff and shared user.
tags: [glossary, vocabulary]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T04:55:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# Glossary

| Term | Meaning |
|---|---|
| **Task** | One unit of work for the worker, as a JSON file: the repo, the base branch, the ticket's text and a budget ([task](/modules/task.md)) |
| **New task** | A task that starts from the base branch and ends in a new pull request |
| **Resolve task** | A task that fixes review threads on an existing agent pull request, from its current head |
| **Round** | One `agy` run inside a task, and the checks and review after it. Consecutive check-fix turns (up to `max_check_fixes`, 5 by default, reset on the optional post-review fix turn) are decoupled from the risk-tiered `0`-or-`1` local CodeRabbit CLI review pass |
| **Fix round** | One resolve task's worth of work on a pull request, ending in one commit with an `Agy-Round` trailer. Capped per pull request |
| **Brief** | The first prompt of a task. It points the agent at the repo's instruction files and states the rules of the run |
| **Fence** | A random marker around untrusted text in a prompt, which the text can't predict and so can't close |
| **Protected path** | A path the agent must never change: the repo's configured ones, its instruction files, and CodeRabbit's config files in every repo |
| **Instruction files** | The repo's own agent instructions, such as `AGENTS.md`, `CLAUDE.md` or `GEMINI.md` |
| **Work root** | `~/.agy-sdlc/work`, which holds checkouts and is the only place `agy` may write |
| **State root** | `~/.agy-sdlc/state`, which holds git directories, outputs, task files and locks, out of the agent's reach |
| **Outcome** | The worker's verdict: `ready_for_pr`, `unreviewed`, `needs_human` or `failed` |
| **Unreviewed** | A change that passed every check with no CodeRabbit review to cover it, as the repo config turned it off or it failed to run or to finish. It goes up as a draft for the owner, which only they make ready |
| **Owner** | The person the framework works for. Their threads count, they are asked to review, and their new review restarts the round count |
| **Review bots** | Bot reviewers whose threads count too, such as CodeRabbit |
| **Last word** | Whether the agent answered a thread last. A thread counts until it has, and after that only the owner's follow-up reopens it |
| **Cap** | The most fix rounds a pull request gets since the owner's last review, 5 by default |
| **Handoff** | Labeling a pull request `needs-human`, assigning it to the owner and explaining why in a comment. Nothing more runs on it until the owner reviews. A fix round hands off only for a thread that needs the owner's decision, or for a round that needs a person as a whole |
| **Verdict** | The agent's answer to a review thread: `fixed`, `invalid` (it is sure the thread is mistaken) or `needs_person` (a choice, a doubt, or what it can't do). Each is answered on the thread ([publish](/workflows/publish.md)) |
| **Backed** | A thread someone other than the owner or CodeRabbit started, once it counts: the owner reacted 👍 or ❤️ to it or replied in it, or, for a teammate, CodeRabbit replied in it ([resolve](/workflows/resolve.md)) |
| **Lease** | The condition a push carries: the branch must not exist yet, or must still be at the commit the change was made on. A push never overwrites anything |
| **Adopt** | Accepting a branch that already holds the exact change being pushed, left by an earlier attempt that stopped before recording it |
| **Shared user** | Running agent code as a user that can read the owner's GitHub login: `agy-worker run` or `serve`, or the tasks `agy-orchestrator serve` runs itself. Accepted only on a single-user machine, with `--shared-user` |
| **The owner's login** | The owner's GitHub token, from `agy-orchestrator login` through the App, with which the agent does everything on GitHub in the owner's name ([githubauth](/modules/githubauth.md)) |
| **Agent marker** | The hidden comment in everything the agent posts on a pull request. The agent posts as the owner, so the marker on the owner's comments is how its words are told from the owner's ([resolve](/workflows/resolve.md)) |
| **Record** | The orchestrator's row for one ticket, from intake to merge, with every state change and its reason ([store](/modules/store.md)) |
| **Pass** | One `agy-orchestrator tick`: tickets in, worker results in, and at most one step for every unfinished record |
| **Source** | A ticket system the orchestrator reads, GitHub Issues or Jira ([tickets](/modules/tickets.md)) |
| **Defuse** | Making quoted text inert on GitHub: breaking mentions and closing keywords, removing skip directives, and quoting it as code |
