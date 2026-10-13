---
type: Architecture
title: How work flows
description: How a task becomes a pull request and review becomes fix rounds, the files passed between the commands, and the trust boundary each command sits behind.
tags: [architecture, flow, trust-boundaries]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T23:40:00Z }
---

# How work flows

Three commands, joined by files on disk. Each command trusts nothing the one
before it wrote.

```mermaid
flowchart TD
    T[task file] --> RUN["run<br/>clone, agy edits, checks, CodeRabbit"]
    RUN -->|ready_for_pr| OUT[(result.json + change.patch)]
    RUN -->|needs_human or failed| STOP[a person decides]
    OUT --> PUB["publish<br/>re-verify, push as the App, open the PR"]
    PUB --> PR[pull request on agy/KEY]
    PR --> REV[owner and CodeRabbit review]
    REV --> RES["resolve<br/>decide, plan a fix round"]
    RES -->|unanswered threads| RT[resolve task file]
    RT --> RUN
    OUT -->|resolve task| PUB2["publish<br/>push the fix, reply Fixed in sha"]
    PUB2 --> PR
    RES -->|cap, disagreement or repeated failure| HO["handoff<br/>needs-human label, assigned to the owner"]
```

## The files

| File | Written by | Read by | Holds |
|---|---|---|---|
| task JSON | a person, or `resolve` into `~/.agy-sdlc/state/tasks/` | `run`, `publish` | the [task](/modules/task.md): repo, base branch, ticket text, budget, and for a fix round the pull request and its threads |
| `result.json` | `run` | `publish`, `resolve` | the outcome, the reason, every round's checks and review, tokens, and for a fix round which threads were fixed |
| `change.patch` | `run` | `publish` | the binary diff of the verified change against its parent commit |
| the publish record | `publish`, in its own state | `publish` | what was pushed and opened, and which steps failed, so a retry redoes only those |
| `<task>.attempts.json` | `resolve` | `resolve` | how often a fix round has failed on one commit |

Checkouts live under the **work root**, `~/.agy-sdlc/work/<task>`, the only
place `agy` may write. Git directories and every file above live under the
**state root**, `~/.agy-sdlc/state`, out of the agent's reach
([run](/workflows/run.md) has the layout).

## Trust boundaries

| Command | Runs agent-written code | Holds | Trusts |
|---|---|---|---|
| `run` | yes: the agent itself, the repo's setup and checks | no token and no key; it refuses to start as a user that can read the App key, unless `--shared-user` says this is a pilot | nothing the agent says; it reads the working tree |
| `publish` | no | a one-hour installation token for one repo, minted from the App key | nothing in `run`'s output: it re-checks the parent commit, the patch and every text it posts |
| `resolve` | no | a read token, and write tokens for labels and handoffs | only threads the owner or CodeRabbit started; the pull request's own commits for the round count |

*Why the split:* `run` executes code the agent wrote, as its own user and
with network access, and a process it starts can outlive it. On the same user
as the App key, that code could read the key. So `run` belongs to a user that
can't, and `publish` and `resolve`, which need the key, never run agent code
([Security](/standards/security.md)).

## Exit codes

Every command exits `0` when done: ready for a pull request, published, or
nothing to do. It exits `2` when a person is needed, and `1` when it failed.
