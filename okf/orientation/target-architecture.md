---
type: Architecture
title: Target architecture
description: The 8-layer architecture built today and how its backends cut over to Google Cloud Run, Firestore, Pub/Sub, Secret Manager, and Vertex AI.
tags: [architecture, orchestrator, adk, design]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T04:55:00Z }
---

# Target architecture

This concept documents how the 8-layer architecture built today maps onto
future cloud hosting and remote execution. Everything in the first section is
already implemented in Go and enforced by [Architecture tests](/tooling/architecture-tests.md);
the second section describes the cloud cutover that plugs behind the existing
store, queue, and model interfaces.

## Built today

- **8-layer `internal/` DAG:** `platform`, `hydrator`, `planner`, `worker`,
  `validator`, `publisher`, `orchestrator`, and `check`, with strict transitive
  import isolation verified for both `darwin` and `linux`.
- **Orchestrator control plane:** durable state machine, GitHub Issues and Jira
  Cloud sources (including scoped Jira API tokens via Atlassian's gateway and
  activity-based project discovery), wake-aware scheduled prompts, PR
  `adopt`/`drop` and pre-PR `cancel`/per-record `pause`, task table, directory
  and Unix-socket queues, per-run and per-ticket spend budgets, macOS and
  Microsoft Teams notifications, and the loopback Web UI ([orchestrate](/workflows/orchestrate.md)).
- **Read-only planning and unified hydration:** headless `planner.Agy` (default
  under `serve --shared-user`) with read-only checkouts, tracked `REPO-FILES`,
  grill-me open questions, and interactive `/replan` ticket discussion loops;
  ADK Go v2 agents (`planner.Agents`) over Ollama or Gemini/Vertex AI
  (`provider: "gemini"`, supporting `GOOGLE_GENAI_USE_VERTEXAI` and
  `GOOGLE_GENAI_USE_ENTERPRISE`, [models](/modules/models.md)); async
  `ModelPool`; and unified post-route context hydration (Layer 1 native
  attachments/links + Layer 2 opt-in read-only MCP, [hydrator](/modules/hydrator.md)).
- **Hardened execution and publishing:** bounded parallel worker slots
  (`slot-1`..`slot-8`), checkout-scoped `SlotSettings` and `TreeCommandRules`,
  optional macOS Seatbelt `sandbox_checks`, checkpoint continuations, 2-parent
  base syncs, two-tier hard-protected vs. review-held paths, risk-tiered
  0-or-1-pass local CodeRabbit CLI review, GitHub App device-flow and
  fine-grained PAT (`auth_mode: "token"`) auth, two-step Draft→Ready→Reviewer
  Handoff, and signed GitHub/Jira webhooks ([intake](/modules/intake.md)).

## 8-layer module DAG and cloud cutover

```mermaid
flowchart TB
    subgraph Cloud["Future Cloud Run Control Plane (or Local Mac Orchestrator Today)"]
        direction TB
        ORCH["cmd/agy-orchestrator<br/>internal/orchestrator/{orchestrator,store,tickets,intake,notify,page,usage,doctor,launchd}"]
        PUB["internal/publisher/{flow,publish,resolve}"]
        PLAN["internal/planner/{planner,models}<br/>(only packages importing ADK + genai)"]
        HYD["internal/hydrator/hydrator<br/>(Layer 1 native + Layer 2 MCP)"]
        ORCH --> PUB
        ORCH --> PLAN
        ORCH --> HYD
    end

    subgraph Backends["Swappable State & Transport Interfaces"]
        DB[("Store<br/>Local table/ → Firestore")]
        MQ[("Queue<br/>Local queue/ or Unix socket → Pub/Sub + GCS")]
        SEC[("Secrets<br/>0600 files → Secret Manager")]
        LLM[("Models<br/>Ollama / Gemini API → Vertex AI")]
    end

    subgraph Mac["Engineer's Mac Worker (or Remote agy when available)"]
        direction TB
        WORK["cmd/agy-worker (stdlib + internal only)<br/>internal/worker/{worker,run,workspace,turn,seatbelt}"]
        VAL["internal/validator/validator<br/>(checks + guards + 0/1-pass CLI review)"]
        WORK --> VAL
    end

    subgraph Base["Shared Platform Foundation"]
        PLAT["internal/platform/*<br/>(non-GitHub adapters: agy, coderabbit, ctxbundle, gitx, layout, lock, proc, queue, repoconfig, secretscan, task)"]
        GHPLAT["internal/platform/{app,githubapp,githubauth}<br/>(restricted to publisher, orchestrator, cmd)"]
    end

    ORCH & PUB --> GHPLAT
    ORCH & PUB & PLAN & HYD & WORK & VAL --> PLAT
    ORCH <--> DB & MQ & SEC
    PLAN <--> LLM
    MQ <-->|"pull task / return result + patch"| WORK
```

## Cloud hosting and local parity

- **Triggers.** Locally, the orchestrator polls ticket sources and open pull
  requests with no public endpoint required. On Cloud Run, GitHub and Jira
  webhooks hit [intake](/modules/intake.md), which verifies constant-time
  HMAC-SHA256 signatures, deduplicates signed bodies, and triggers the same
  read-from-source pass as polling.
- **Models at cutover.** Vertex AI Gemini in the company project runs through
  the existing `provider: "gemini"` backend in [models](/modules/models.md)
  (`GOOGLE_GENAI_USE_VERTEXAI=true`), without changing planner code.
- **Worker and remote `agy`.** [run](/workflows/run.md) pulls tasks from the
  queue rather than accepting inbound pushes. Because `agy` runs on each
  engineer's sign-in, workers stay on engineers' Macs (pulling over Pub/Sub
  instead of the local directory/Unix socket) until Antigravity's remote `agy`
  execution ships as an alternate edit backend whose patch the worker still
  verifies deterministically.
- **MCP hydration in cloud mode.** Layer 1 deterministic native hydration
  (GitHub/Jira APIs, attachments, HAR scrubbing) moves cleanly to Cloud Run.
  Layer 2 opt-in MCP hydration currently discovers local `agy` standalone and
  plugin-bundled MCP servers on the Mac; in a cloud deployment it either stays
  disabled, delegates to a Mac/remote `agy` session with the engineer's MCP
  grants, or binds to centrally hosted read-only MCP endpoints.
- **Publisher and secrets.** [publish](/workflows/publish.md) and
  [resolve](/workflows/resolve.md) run on the orchestrator side. In `app` mode
  the owner's renewing GitHub login (or an App private key in Secret Manager to
  post agent replies as the App bot while keeping PRs and `@coderabbitai`
  requests in the engineer's name, since CodeRabbit ignores bots) moves from
  mode-`600` files to Secret Manager. In `token` mode a fine-grained PAT is
  stored in Secret Manager and rotated manually.

*Why the orchestrator decides and the worker only executes:* the inner loop of
edit, check, guard, and review is deterministic code with zero third-party
dependencies and zero GitHub credentials, so it behaves identically whether
driven locally or from Cloud Run.

| Cloud piece | Local stand-in |
|---|---|
| Cloud Run services | plain Go binaries (`agy-orchestrator`, `agy-worker`) or container images |
| Pub/Sub + Cloud Storage | local queue directory (`~/.agy-sdlc/queue`) or group-ACL Unix socket |
| Firestore | local JSON task table (`~/.agy-sdlc/orchestrator/table/`) |
| Secret Manager | mode-`600` secret files under `~/.agy-sdlc/secrets/` |
| Vertex AI | headless `planner.Agy` (`--shared-user`), Ollama, or Gemini API (`models`) |
| Emulators (`PUBSUB_EMULATOR_HOST`, `FIRESTORE_EMULATOR_HOST`) | integration test targets before cloud cutover |
