---
type: Architecture
title: Target architecture
description: The ADK orchestrator, ticket sources, intake and triggers the commands are built to plug into, with Google Cloud mocked locally.
tags: [architecture, orchestrator, adk, design]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T00:00:00Z }
---

# Target architecture

This concept is written ahead of the code it describes, which is what its
`draft` status means. The commands in [Workflows](/workflows/index.md) are the
pieces it drives; their contracts are designed so that the orchestrator calls
them instead of a person.

```text
GitHub Issues ─┐ assigned to the owner,
Jira          ─┤ labeled AGY
PR reviews    ─┼─> intake ─> queue ─> ADK orchestrator ─> task ─> Mac worker (run)
Schedule      ─┘                          │      ▲                    │
                                          │      └─ result + patch ───┘
                                          └─> publisher (publish, resolve) ─> pull request, ticket link
```

## The parts

- **Ticket sources.** GitHub Issues and Jira, behind adapters that share one
  interface: find qualifying tickets, read one, mark it started, and link the
  result. A ticket qualifies when it is assigned to the owner and labeled
  `AGY`, matched case-insensitively.
- **Other triggers.** Pull request reviews, which reach
  [resolve](/workflows/resolve.md), and a nightly schedule for maintenance
  work such as dependency bumps.
- **Intake.** Verifies each event by a signature, a shared secret or the
  poller's own credentials, dedupes it, records the task and queues it.
- **Orchestrator.** Google's Agent Development Kit, in Go. Its graph is
  intake, triage on a fast model, plan on a stronger one, an approval pause
  for work types not on an allowlist, dispatch, evaluate and resolve. A person
  always merges. It keeps a task table, a budget per task and a round cap,
  and runs one task at a time per ticket or pull request.
- **Worker.** [run](/workflows/run.md), under a dedicated macOS user,
  `agent-runner`, that holds no credentials worth taking. It pulls tasks from
  the queue rather than being pushed to.
- **Publisher.** [publish](/workflows/publish.md) and
  [resolve](/workflows/resolve.md), on the orchestrator's side, where the
  App's key lives in Secret Manager. It also links the pull request on the
  ticket.

*Why the orchestrator decides and the worker only executes:* the inner loop
of edit, check, review and fix is deterministic code, so it behaves the same
under any model, and the agent never holds the context or the credentials to
act on GitHub.

## Hosting, and the local mode

The services target Cloud Run, with Pub/Sub as the queue and Firestore as the
task table. Each service picks its backends from environment variables, so
moving between local and cloud changes configuration, not code.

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
