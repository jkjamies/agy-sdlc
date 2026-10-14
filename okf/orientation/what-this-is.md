---
type: Architecture
title: What this is
description: What agy-sdlc does, the principles it is built on, and how it is driven today.
tags: [overview, architecture, principles]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T17:46:00Z }
---

# What this is

`agy-sdlc` sits between a ticket source and a GitHub repo. It decides what the
work is, has an AI coding agent make the change, verifies the change with the
repo's own checks and a CodeRabbit review, publishes it as a pull request
authored by a GitHub App, and turns review on that pull request into further
fix rounds until a person takes over.

The agent is [Antigravity](https://antigravity.google)'s CLI, `agy`, run
headless on a Mac. Everything else is plain Go with no AI in it.

| Part | Job | Where |
|---|---|---|
| Worker | Clone the repo, let `agy` edit, run the checks and the review, feed failures back, and package the result | [run](/workflows/run.md) |
| Publisher | Put a verified change on GitHub as the App: push, open the pull request as a draft, or ready and asking for review where the repository can't have drafts, answer threads, hand off | [publish](/workflows/publish.md) |
| Resolver | Ask CodeRabbit to review each head of a draft, make it ready for the owner once CodeRabbit has had its say, and decide when review threads start a fix round, planned as a task | [resolve](/workflows/resolve.md) |
| Orchestrator | Find work in GitHub Issues and Jira, hand it to the worker, publish it, link it on the ticket, and run review rounds to the end | [orchestrate](/workflows/orchestrate.md) |

## Principles

- **Target repos stay unchanged.** Everything the framework knows about a repo
  lives in its [repo config](/modules/repoconfig.md) here, never in the repo.
  *Why:* the framework must attach to any repo, and loop or automation context
  committed to a target repo would be read by every agent and person working
  there, including on work the framework never touches.
- **The agent only edits.** It never commits, pushes, runs CodeRabbit or holds
  a token. The worker reads the working tree and makes every decision about
  the change. *Why:* headless `agy` can report success after a tool was
  denied, or return a previous turn's report unchanged, so nothing it says
  about its own work is evidence.
- **Nothing leaves the machine unverified.** The repo's checks run first, then
  a CodeRabbit CLI review. Failures go back into the same `agy` conversation a
  bounded number of times; after that a person decides.
- **Untrusted text stays data.** Tickets, pull request text, review comments
  and the agent's own output are fenced in prompts, never run, and made inert
  before anything is posted to GitHub ([Security](/standards/security.md)).
- **Separate identities for separate trust.** The commands that hold the
  GitHub App's key never run agent-written code, and the one that runs it
  refuses a user that can read the key.
- **Enterprise first.** The design targets an organization with GitHub
  Enterprise Cloud, the company's Jira, paid CodeRabbit and enterprise
  Antigravity sign-in. A personal repo proves the mechanics: the pilot is
  KodalityWasm, an Astro site, through `config/repos/kodalitywasm.json`.

## How it is driven

The orchestrator polls the ticket sources and drives everything else. The
worker takes tasks from the orchestrator's queue and runs them. They are two
processes ([How work flows](/orientation/how-work-flows.md)):

```sh
go build -o bin/ ./cmd/...
./bin/agy-orchestrator serve             # holds the App key; never runs agent code
./bin/agy-worker serve --shared-user     # runs the agent and the checks
```

Today both run as the owner, which `--shared-user` acknowledges: the checks
could read the App key. They are designed to run as two users, the worker as
`agent-runner`, which reaches the orchestrator only through a socket. The
code is ready; the user and the group are the owner's to make
([Machine setup](/tooling/machine-setup.md)).

Each command also runs by hand, with a hand-written [task](/modules/task.md):

```sh
./bin/agy-worker run --task examples/tasks/kodalitywasm-sitemap-lastmod.json
./bin/agy-worker publish --task examples/tasks/kodalitywasm-sitemap-lastmod.json
./bin/agy-worker resolve --repo kodalitywasm --pr 51
```

With models configured, the orchestrator triages and plans each ticket on
ADK agents, and waits for the owner's approval of the plan before the agent
starts ([orchestrate](/workflows/orchestrate.md)). Signed GitHub and Jira
webhooks can start a pass sooner ([intake](/modules/intake.md)). Cloud
hosting is designed in [Target architecture](/orientation/target-architecture.md).
