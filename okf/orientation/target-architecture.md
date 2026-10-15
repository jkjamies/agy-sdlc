---
type: Architecture
title: Target architecture
description: The ADK orchestrator, ticket sources, intake and triggers the commands are built to plug into, with Google Cloud mocked locally.
tags: [architecture, orchestrator, adk, design]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T04:55:00Z }
---

# Target architecture

This concept is written ahead of the code it describes, which is what its
`draft` status means. In code, and described in their own concepts, are:
- the orchestrator's state machine, the ticket sources, the task table and
  the queue ([orchestrate](/workflows/orchestrate.md));
- triage and planning on ADK, and the approval pause
  ([triage](/modules/triage.md));
- signed webhooks ([intake](/modules/intake.md)) and the worker's socket
  ([queue](/modules/queue.md));
- one program for a single-user Mac, the orchestrator running the worker's
  loop itself ([worker](/modules/worker.md));
- the budgets: each run's ([run](/workflows/run.md)), and each ticket's
  spend cap ([orchestrate](/workflows/orchestrate.md)).

What follows is how they fit the design still ahead of them: cloud hosting,
Vertex AI models at cutover, the nightly schedule, and the worker's own
macOS user.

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
  and Jira webhooks reach an intake endpoint, which is in code
  ([intake](/modules/intake.md)). It does three things:
  - verifies each event: an HMAC-SHA256 of the body in GitHub's
    `X-Hub-Signature-256` or Jira's `X-Hub-Signature`, compared in constant
    time;
  - dedupes events by their signed bodies, since the delivery ID is a
    header the signature doesn't cover;
  - starts the same pass that polling runs.

  A nightly schedule adds maintenance work, such as dependency bumps.
- **Models at cutover.** Vertex AI Gemini in the company project, through the
  same [models](/modules/models.md) interface that Ollama serves locally.
- **Worker.** [run](/workflows/run.md), under a dedicated macOS user,
  `agent-runner`, that holds none of the owner's credentials, only its own
  sign-ins. It pulls tasks from the queue rather than being pushed to.
  - **Reaching the queue:** through a Unix socket the orchestrator serves,
    which only the two users' group may connect to. The worker touches no
    file of the orchestrator's: it claims tasks and hands in reports, with
    the files publishing reads, over the socket ([queue](/modules/queue.md)).
    That is in code; the user and the group are the owner's to make
    ([Machine setup](/tooling/machine-setup.md)).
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
| Cloud Scheduler | a manual trigger, or launchd |
| `GOOGLE_CLOUD_PROJECT` | any placeholder ID, which the emulators accept |

GitHub, the GitHub App, CodeRabbit and the `agy` sign-in stay real in local
mode. Jira runs against mocks and recorded fixtures until a company instance
is connected.
