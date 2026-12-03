---
type: Architecture
title: Target architecture
description: The ADK orchestrator, ticket sources, intake and triggers the commands are built to plug into, with Google Cloud mocked locally.
tags: [architecture, orchestrator, adk, design]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T04:55:00Z }
---

# Target architecture

This concept is written ahead of the code it describes, which is what its
`draft` status means. In code, and described in their own concepts, are:
- the orchestrator's state machine, the ticket sources, the task table and
  the queue ([orchestrate](/workflows/orchestrate.md));
- runtime-agnostic triage, grill-me, and planning on `agy` or ADK, and the
  approval pause ([planner](/modules/planner.md), [adk](/modules/adk.md));
- signed webhooks ([intake](/modules/intake.md)) and the worker's socket
  ([queue](/modules/queue.md));
- one program for a single-user Mac, the orchestrator running the worker's
  loop itself ([worker](/modules/worker.md));
- the budgets: each run's ([run](/workflows/run.md)), and each ticket's
  spend cap ([orchestrate](/workflows/orchestrate.md)).

What follows is how they fit the design still ahead of them: cloud hosting
and Vertex AI models at cutover.

```text
GitHub Issues ─┐ assigned to the owner,
Jira          ─┤ labeled AGY
PR reviews    ─┴─> intake ─> queue ─> ADK orchestrator ─> task ─> Mac worker (run)
                                          │      ▲                    │
                                          │      └─ result + patch ───┘
                                          └─> publisher (publish, resolve) ─> pull request, ticket link
```

## The parts

- **Triggers.** Locally, the orchestrator polls the ticket sources and its
  open pull requests, so it needs no public endpoint. On Cloud Run, GitHub
  and Jira webhooks reach an intake endpoint, which is in code
  ([intake](/modules/intake.md)). It does three things:
  - verifies each event: an HMAC-SHA256 of the body in GitHub's
    `X-Hub-Signature-256` or Jira's `X-Hub-Signature`, compared in constant
    time;
  - dedupes events by their signed bodies, since the delivery ID is a
    header the signature doesn't cover;
  - starts the same pass that polling runs.
- **Models at cutover.** Vertex AI Gemini in the company project (using
  Workload Identity / Application Default Credentials or a private
  `credentials_file`), through the same [models](/modules/models.md) and
  `runtime.adk` configuration that Gemini Developer API uses locally.
- **Worker.** [run](/workflows/run.md), which pulls tasks from the queue
  rather than being pushed to, running either `agy` (`cmd/agy-worker`) or Go
  ADK v2 (`cmd/adk-worker`, zero `agy` CLI required). On a single-user Mac, as
  the owner runs it, the orchestrator runs it in its own process
  ([worker](/modules/worker.md)) with whichever runtime `runtime.code` selects.
  On a Mac with a second user, it can run as that user, `agent-runner`, which
  holds none of the owner's credentials, only its own sign-ins.
  - **Reaching the queue** then: through a Unix socket the orchestrator
    serves, which only the two users' group may connect to. The worker
    touches no file of the orchestrator's: it claims tasks and hands in
    reports, with the files publishing reads, over the socket
    ([queue](/modules/queue.md)). The user and the group are system
    changes ([Machine setup](/tooling/machine-setup.md)).
- **Publisher.** [publish](/workflows/publish.md) and
  [resolve](/workflows/resolve.md) run on the orchestrator's side, where the
  owner's GitHub login, which renews itself, lives in Secret Manager.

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
| `GOOGLE_CLOUD_PROJECT` | any placeholder ID, which the emulators accept |

GitHub, the GitHub App, CodeRabbit, and the selected runtime (`agy` or ADK
over Gemini/Vertex) stay real in local mode. Jira runs against mocks and
recorded fixtures until a company instance is connected.
