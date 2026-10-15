---
type: Architecture
title: What this is
description: What agy-sdlc does, the principles it is built on, and how it is driven today.
tags: [overview, architecture, principles]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T20:30:00Z }
---

# What this is

`agy-sdlc` sits between a ticket source and a GitHub repo. It decides what the
work is, has an AI coding agent make the change, verifies the change with the
repo's own checks and a CodeRabbit review, publishes it as a pull request in
its owner's name, marked as the agent's work, and turns review on that pull
request into further fix rounds until a person takes over.

The agent is [Antigravity](https://antigravity.google)'s CLI, `agy`, run
headless on a Mac. Everything else is plain Go with no AI in it.

| Part | Job | Where |
|---|---|---|
| Worker | Clone the repo, let `agy` edit, run the checks and the review, feed failures back, and package the result | [run](/workflows/run.md) |
| Publisher | Put a verified change on GitHub in the owner's name, through the App: push, open the pull request as a draft, or ready and asking for review where the repository can't have drafts, answer threads, hand off | [publish](/workflows/publish.md) |
| Resolver | Ask CodeRabbit to review each head of a draft, make it ready for review once CodeRabbit has had its say, and decide when review threads start a fix round, planned as a task | [resolve](/workflows/resolve.md) |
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
- **Separate identities for separate trust.** Agent-written code never runs
  as a user that can read the owner's GitHub login, unless `--shared-user`
  says the machine has only the one user. The commands that hold the login
  run it only then.
- **The owner's name, the agent's mark.** The agent acts on GitHub as the
  owner, through the App, so it can do only what the owner can, and no App
  key sits on any machine. Its pull requests say plainly that the agent
  wrote them ([publish](/workflows/publish.md)).
- **Enterprise first.** The design targets an organization with GitHub
  Enterprise Cloud, the company's Jira, paid CodeRabbit and enterprise
  Antigravity sign-in. A personal repo proves the mechanics: the pilot is
  KodalityWasm, an Astro site, through `config/repos/kodalitywasm.json`.

## How it is driven

The orchestrator polls the ticket sources and drives everything else. The
worker takes tasks from the orchestrator's queue and runs them. On a
single-user Mac they are one program
([How work flows](/orientation/how-work-flows.md)):

```sh
agy-orchestrator login                 # once: log in to GitHub as yourself
agy-orchestrator serve --shared-user   # holds the login, and runs the agent and the checks
```

Both binaries install from a release of this repository, or build from a
checkout ([Running it](/tooling/operations.md)).

`--shared-user` acknowledges that the checks then run as the owner, and
could read the owner's login. The design is two users, with the worker,
`agy-worker serve`, as `agent-runner`, which reaches the orchestrator only
through a socket. The code is ready; the user and the group are the
owner's to make ([Machine setup](/tooling/machine-setup.md)).

Each command also runs by hand, with a hand-written [task](/modules/task.md):

```sh
agy-worker run --task examples/tasks/kodalitywasm-sitemap-lastmod.json --config config/repos
agy-worker publish --task examples/tasks/kodalitywasm-sitemap-lastmod.json --config config/repos
agy-worker resolve --repo kodalitywasm --pr 51 --config config/repos
```

With models configured, the orchestrator triages and plans each ticket on
ADK agents, and waits for the owner's approval of the plan before the agent
starts ([orchestrate](/workflows/orchestrate.md)). Signed GitHub and Jira
webhooks can start a pass sooner ([intake](/modules/intake.md)). Cloud
hosting is designed in [Target architecture](/orientation/target-architecture.md).
