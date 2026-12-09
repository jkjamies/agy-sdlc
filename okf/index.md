---
okf_version: "0.2"
bundle: agy-sdlc
---

# agy-sdlc — knowledge bundle

The canonical knowledge for `agy-sdlc`: a repo-agnostic framework that turns a
ticket, scheduled prompt, or adopted pull request into verified changes on
GitHub. Antigravity (`agy`) makes the change on a Mac, the target repo's own
checks and risk-tiered CodeRabbit reviews verify it, the orchestrator publishes
it in the owner's name through a GitHub App (or opt-in fine-grained personal
access token) marked as the agent's work, and review threads, failing checks,
top-level owner comments, and base-branch syncs drive fix rounds. Changes
without review coverage (CodeRabbit off or failed), with bypassed blocking CLI
findings, or touching review-held paths open as held drafts for the owner;
branch-only schedules (`pr: false`) push verified commits straight to
`agy/sched-<id>`. New here? Start with [what this is](/orientation/what-this-is.md).

# Orientation

* [orientation](/orientation/index.md) - What the framework is, how a ticket becomes a pull request and review becomes fix rounds, the architecture it is built toward, and the vocabulary.

# Standards

* [standards](/standards/index.md) - The rules every change obeys: the security model, the Go conventions, and this bundle's format.

Changing anything that touches the agent, the checks, git or GitHub?
[Security](/standards/security.md) is the one to read first.

# Workflows

* [workflows](/workflows/index.md) - The four workflows end to end: `orchestrate` drives intake, hydration, planning, approval, and lifecycle; `run` makes and verifies a change; `publish` puts it on GitHub; `resolve` promotes pull requests and plans fix rounds.

# Modules

* [modules](/modules/index.md) - All 37 package concepts across the 8 internal layers (`platform`, `hydrator`, `planner`, `worker`, `validator`, `publisher`, `orchestrator`, and `check`) plus the two CLI binaries (`agy-orchestrator` and `agy-worker`).

# Tooling

* [tooling](/tooling/index.md) - CI gates, OKF conformance, architecture and lint tests, code review, agent skills, releases, machine setup, and the day-to-day runbook.
