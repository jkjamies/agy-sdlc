# Bundle Update Log

## 2026-10-13

* **Creation**: [models](/modules/models.md), [triage](/modules/triage.md)
  and [Architecture tests](/tooling/architecture-tests.md).
  - Triage and planning run as ADK Go v2 agents, on Ollama locally through
    a standard-library adapter, or on Gemini through genai.
  - The owner's `/approve` comment releases work that needs approval.
  - The plan reaches the coding agent fenced.
  - ADK and genai are the module's first dependencies, held by tests to the
    two packages that use them, and out of the worker.
* **Update**: [orchestrate](/workflows/orchestrate.md),
  [Target architecture](/orientation/target-architecture.md),
  [Go conventions](/standards/go-conventions.md), [Security](/standards/security.md),
  [task](/modules/task.md), [run package](/modules/run.md),
  [tickets](/modules/tickets.md) and [Machine setup](/tooling/machine-setup.md),
  for the models, approval and the plan.
* **Correction**: [What this is](/orientation/what-this-is.md),
  [Machine setup](/tooling/machine-setup.md) and
  [orchestrate](/workflows/orchestrate.md) said the orchestrator and the
  worker run as two users sharing a queue. The code makes every directory 700
  and every file 600, so they run as one user today, with `--shared-user`. The
  two-user split, with group-shared queue and outputs, is in
  [Target architecture](/orientation/target-architecture.md). Found by the
  CodeRabbit CLI review.
* **Update**: [orchestrate](/workflows/orchestrate.md), [publish](/workflows/publish.md),
  [flow](/modules/flow.md), [queue](/modules/queue.md), [store](/modules/store.md),
  [tickets](/modules/tickets.md), [Security](/standards/security.md),
  [CLI](/modules/cli.md) and [Machine setup](/tooling/machine-setup.md), after
  an independent review of the orchestrator.
  - The publisher keeps its records in its own state, and checks them on
    every read.
  - A worker's report moves only the record waiting for it.
  - Every failing step has a limit before a person takes over, and fix-round
    failures are counted by the orchestrator.
  - Messages are saved and posted later, so none holds the work back.
  - The queue rejects files it can't use.
  - Jira checks the assignee when it reads a ticket again.
* **Correction**: [Security](/standards/security.md) said every text the
  publisher posts is scanned for credentials, but the GitHub link comment
  wasn't. The comment now carries only the pull request's URL. The
  orchestrator also said linking twice changes nothing; that holds for
  Jira's links, not for GitHub's comments.
* **Creation**: [orchestrate](/workflows/orchestrate.md),
  [tickets](/modules/tickets.md), [store](/modules/store.md),
  [queue](/modules/queue.md), [flow](/modules/flow.md) and
  [app](/modules/app.md).
  - The orchestrator: a durable state machine that polls GitHub Issues and
    Jira, hands tasks to the worker through a directory queue, publishes,
    links the ticket, and runs review rounds to the end.
  - The worker side: `agy-worker serve`.
  - Publishing and planning a round moved out of the CLI, so the CLI and the
    orchestrator share one implementation.
* **Update**: [What this is](/orientation/what-this-is.md),
  [Target architecture](/orientation/target-architecture.md),
  [Security](/standards/security.md), [Machine setup](/tooling/machine-setup.md),
  [CLI](/modules/cli.md), [lock](/modules/lock.md), the glossary and the
  workflows, for the orchestrator. The target architecture keeps only what is
  still ahead of the code: models at triage and plan, webhooks, cloud hosting
  and the worker's own user.
* **Update**: [publish package](/modules/publish.md). A handoff posts its
  comment only after the label and the assignment succeed, so a retry after a
  partial failure can't post it twice, and the resolver can't take a handoff
  that has a comment but no label as already done. Found by the CodeRabbit
  CLI review.
* **Update**: [publish](/workflows/publish.md) and the
  [publish package](/modules/publish.md). A record is done only when every
  step for its task is, so a crash after the push no longer strands the pull
  request or the threads. Requesting review became a step of its own that a
  retry repeats, and a retry adopts a pull request a crashed attempt opened.
  Found by the CodeRabbit CLI review of the Step 2 pull request.
* **Initialization**: the bundle, in Open Knowledge Format v0.2. It covers the
  worker, the publisher and the resolver, the security model they share, the
  Go conventions, CI and the machine setup, with the repo-root `AGENTS.md` as
  its entry point and conformance tests in `internal/okfcheck`. The concepts
  were written from the code by Claude Code and wait for a person's
  verification.
