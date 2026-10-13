---
type: Architecture
title: Target architecture
description: The ADK orchestrator, ticket sources, intake and triggers the commands are built to plug into, with Google Cloud mocked locally.
tags: [architecture, orchestrator, adk, design]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T23:46:00Z }
---

# Target architecture

This concept is written ahead of the code it describes, which is what its
`draft` status means. The orchestrator's state machine, the ticket sources,
the task table and the queue are in code and described in
[orchestrate](/workflows/orchestrate.md). What follows is the design around
them: models at the triage and plan steps, webhooks, cloud hosting and the
worker's own user.

```text
GitHub Issues ─┐ assigned to the owner,
Jira          ─┤ labeled AGY
PR reviews    ─┼─> intake ─> queue ─> ADK orchestrator ─> task ─> Mac worker (run)
Schedule      ─┘                          │      ▲                    │
                                          │      └─ result + patch ───┘
                                          └─> publisher (publish, resolve) ─> pull request, ticket link
```

## The parts

- **Triggers.** Locally, the orchestrator polls the ticket sources and its
  open pull requests, so it needs no public endpoint. On Cloud Run, GitHub
  and Jira webhooks reach an intake endpoint that does three things:
  - verifies each event: GitHub's `X-Hub-Signature-256` HMAC compared in
    constant time, or a shared secret for Jira;
  - dedupes events by delivery ID;
  - hands each one to the same pass that polling feeds.

  A nightly schedule adds maintenance work, such as dependency bumps.
- **Triage and plan on models.** Google's Agent Development Kit (ADK) for Go
  runs at the two steps that need judgement:
  - **Triage** runs on a fast model and returns the kind of work, its risk,
    and whether it is workable.
  - **Plan** runs on a stronger one and returns a plan the agent gets with
    the ticket, fenced as untrusted text, since the ticket shaped it.
  - **Output and input:** both return JSON against an output schema. The
    ticket text goes in the user content, never in an agent's instruction,
    because ADK fills `{name}` placeholders in instructions from session state,
    and a ticket containing braces would break the run.
  - **Models:** Ollama locally, through a small adapter to ADK's model
    interface; Vertex AI Gemini in the company project; a fake in tests.
- **The approval pause.** Work types off an allowlist wait in `approval`
  until the owner comments `/approve` on the ticket. The pause lives in the
  task table, so it survives any restart and needs nothing from ADK's own
  interrupts.
- **A budget per task.** Tokens and reviews counted against a cap, alongside
  the round cap that already holds.
- **Worker.** [run](/workflows/run.md), under a dedicated macOS user,
  `agent-runner`, that holds no credentials worth taking. It pulls tasks from
  the queue rather than being pushed to.
  - **Sharing:** the queue and the worker's outputs are shared with the
    orchestrator's user through a group, with setgid directories and group
    modes. Today the framework makes every directory 700 and every file 600,
    which only works for one user.
- **Publisher.** [publish](/workflows/publish.md) and
  [resolve](/workflows/resolve.md) run on the orchestrator's side, where the
  App's key lives in Secret Manager.

*Why the orchestrator decides and the worker only executes:* the inner loop
of edit, check, review and fix is deterministic code, so it behaves the same
under any model, and the agent never holds the context or the credentials to
act on GitHub.

## Hosting, and the local mode

The services target Cloud Run, with Pub/Sub as the [queue](/modules/queue.md)
and Firestore as the [task table](/modules/store.md), behind the interfaces
the local directories already implement. Each service picks its backends from
environment variables, so moving between local and cloud changes
configuration, not code.

| Cloud piece | Local stand-in |
|---|---|
| Cloud Run services | the same container images under Docker, or plain Go binaries |
| Pub/Sub | the Pub/Sub emulator in a container, found through `PUBSUB_EMULATOR_HOST` |
| Firestore | the Firestore emulator, found through `FIRESTORE_EMULATOR_HOST` |
| Secret Manager | files or environment variables readable only by the publisher's user |
| Cloud Scheduler | a manual trigger, or launchd |
| `GOOGLE_CLOUD_PROJECT` | any placeholder ID, which the emulators accept |

GitHub, the GitHub App, CodeRabbit and the `agy` sign-in stay real in local
mode. Jira runs against mocks and recorded fixtures until a company instance
is connected.
