---
type: Architecture
title: What this is
description: What agy-sdlc does, the principles it is built on, and how it is driven today.
tags: [overview, architecture, principles]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }, { by: human:jkjamies, at: 2026-11-18T15:52:00Z }, { by: agent:antigravity, at: 2026-11-30T15:30:00Z }, { by: agent:antigravity, at: 2026-12-09T22:03:00Z }, { by: agent:antigravity, at: 2026-12-17T15:37:00Z }]
---

# What this is

`agy-sdlc` sits between ticket sources (GitHub Issues and Jira), scheduled
prompts, or adopted pull requests and GitHub repositories. It hydrates
ticket context, routes and plans the work (asking clarifying questions before
editing when needed), has an AI coding agent make the change in an isolated
worker slot, verifies the change with the target repo's own checks and
risk-tiered CodeRabbit reviews, publishes it in its owner's name marked as
the agent's work, and turns review threads, failing CI checks, top-level
owner comments, and base-branch syncs into further fix rounds until a person
takes over.

AI runs only at three explicit, bounded stages:
- **Routing, triage, and planning:** headless [Antigravity](https://antigravity.google)
  (`agy`) inside a fresh read-only checkout under `serve --shared-user`
  ([planner](/modules/planner.md)), or ADK Go v2 agents on Ollama or
  Gemini/Vertex AI when running without `--shared-user`
  ([models](/modules/models.md)).
- **Opt-in context hydration (Layer 2):** headless `agy` with exact allowlisted
  read-only MCP tools (`hydrator.AgyMCPRunner`, [hydrator](/modules/hydrator.md)).
- **Code editing:** headless `agy` in a checkout-scoped worker slot
  ([run](/workflows/run.md)).

Every state transition, trust check, git operation, credential scan, review
decision, and GitHub mutation is deterministic plain Go.

| Part | Job | Where |
|---|---|---|
| Orchestrator | Poll GitHub Issues and Jira, evaluate wake-aware scheduled prompts, run async `ModelPool` routing/triage/grill-me planning and unified post-route context hydration, manage owner approval/discussion loops, dispatch tasks, publish, link tickets, send macOS and Teams notifications, and drive review rounds to completion | [orchestrate](/workflows/orchestrate.md) |
| Worker | Clone through a hardened bare repo copy into an isolated slot (`slot-1`..`slot-8`), apply resume checkpoints or 3-way base merges, let `agy` edit, run repo checks and risk-tiered local CodeRabbit CLI review, feed failures back, and package a verified patch | [run](/workflows/run.md) |
| Publisher | Re-verify the patch, protected/review-held paths, symlinks, and credentials; push without overwriting in the owner's name through the App or an opt-in fine-grained PAT ([app](/modules/app.md)); open a draft pull request (or ready without pinging human reviewers where drafts are unsupported), push branch-only `no_pr` schedules to `agy/sched-<id>`, or answer review threads, CI checks, and owner comments | [publish](/workflows/publish.md) |
| Resolver | Drive two-step promotion (Draft waits for CI checks + Gate A base sync → Step 1 marks Ready; Ready asks `@coderabbitai review` and risk-gated `@coderabbitai verify` → Step 2 requests human reviewers and notifies the owner), and turn review threads, failing CI checks, unedited top-level owner comments, and base-branch conflicts/syncs into planned fix rounds or `needs-human` handoffs | [resolve](/workflows/resolve.md) |

## Principles

- **Target repos stay unchanged.** Everything the framework knows about a repo
  is inferred from the GitHub App installation (or PAT in `token` mode) plus
  optional per-repo overrides in `~/.agy-sdlc/orchestrator.json`, never
  committed to the target repository ([repoconfig](/modules/repoconfig.md)).
  *Why:* the framework must attach to any repo, and automation metadata
  committed to a target repo would leak into every developer and agent session
  working there.
- **The agent only edits.** It never commits, pushes, runs CodeRabbit, or holds
  a GitHub/Jira token. The worker reads the working tree directly and makes
  every decision about the change. *Why:* headless `agy` can report `SUCCESS`
  after a tool was denied or return a prior turn's report unchanged, so nothing
  it says about its own work counts as evidence.
- **Deterministic verification before anything leaves the machine.** Every edit
  passes pre- and post-check `HEAD`, two-tier path, conflict-marker, symlink,
  and added-credential guards plus the target repo's configured or inferred
  checks. Local CodeRabbit CLI review is risk-tiered: low-risk `KindNew` PR
  tasks and `KindResolve` PR fix rounds skip local CLI review cleanly as
  `ready_for_pr` (relying on Ready-phase PR review) unless `coderabbit_off` is
  set or `.coderabbit.yaml`/`.yml` (`AlwaysHeld`) was modified (both of which
  return `unreviewed`), while medium/high-risk, untriaged, and `no_pr` tasks
  run at most 1 fresh `--deep --fresh` local CLI pass plus 1 post-review fix
  turn. Pull-request changes without review coverage (`coderabbit_off`,
  `.coderabbit.yaml` edits, or failed CLI review), with bypassed blocking CLI
  findings, or touching review-held paths are held for the owner as
  `needs-human` drafts (and `no_pr` branch-only edits to review-held paths stop
  as `needs_human`).
- **Two-tier path protection.** Hard `protected_paths` (`.github/`, `.claude/`,
  `.gemini/`, `.cursor/`, `.vscode/`) are strictly forbidden because they run
  code on runners or developer machines. Review-held paths (`AGENTS.md`,
  `CLAUDE.md`, `GEMINI.md`, `**/CODEOWNERS`, `.agents/`, `.coderabbit.yaml`/`.yml`)
  may be edited when requested, but always publish to a held `needs-human` draft
  pull request (and are refused on branch-only `no_pr` schedules).
- **Untrusted text stays data.** Tickets, pull request text, review comments,
  hydrated attachments, MCP responses, CI logs, and the agent's own output sit
  inside randomized fences in prompts, are never passed to a shell, and are
  defused and credential-scanned before reaching GitHub or Teams
  ([Security](/standards/security.md)).
- **Separate identities for separate trust.** Agent-written code never runs
  as a user that can read the owner's GitHub login, unless `--shared-user`
  explicitly accepts a single-user Mac. The commands that hold the login run
  agent code only then.
- **The owner's name, the agent's mark.** The agent acts on GitHub as the
  owner, through the App by default (or a fine-grained personal access token in
  `auth_mode: "token"`, [app](/modules/app.md)), so it can do only what the
  owner and the credential's permissions and repository scope allow, and no App
  private key sits on any machine. Its pull requests carry a banner, the
  `agent-authored` label, bot authorship (in `app` mode), and hidden markers on
  every comment ([publish](/workflows/publish.md)).
- **Enterprise first.** The design targets GitHub Enterprise Cloud (including
  managed users' logins), company Jira Cloud (including scoped API tokens),
  paid CodeRabbit, Microsoft Teams channel notifications, and enterprise
  Antigravity sign-in.

## Capabilities at a glance

Beyond the core ticket → PR loop, the framework handles the operational
intricacies of real engineering teams:

- **Unified post-route context hydration:** deterministically pulls pre-pickup
  Jira/GitHub comments, cross-source GitHub PR/commit/`blob/<sha>` permalinks
  (with a checkout-local `os.OpenRoot` fast path), HAR-scrubbed attachments
  staged `0400` with SHA-256 verification, and opt-in Layer 2 read-only MCP
  tool queries gated by a SHA-256 fingerprint and `500k` token cap
  ([hydrator](/modules/hydrator.md)).
- **Interactive grill-me & discussion loop:** `planner.Agy` surfaces open
  questions with recommended defaults alongside a draft plan, pausing in
  `approval` so the owner can answer inline on the ticket, trigger `/replan`,
  or approve defaults with `/approve` ([orchestrate](/workflows/orchestrate.md)).
- **Bounded concurrency:** up to `max_concurrent` (`1..8`, default `3`)
  parallel worker slots (`slot-1`..`slot-8`) confined by checkout-scoped
  `SlotSettings` and sibling-slot denials, paired with an async `ModelPool`
  for non-blocking routing, hydration, triage, and planning
  ([worker](/modules/worker.md)).
- **Checkpoint continuations & 2-parent base syncs:** failed or paused runs
  preserve safe verified patches for `retry --continue`; behind or conflicting
  PRs run verified 2-parent base merges (`Agy-Sync:`) with three-way merge
  conflict staging and independent publisher re-verification
  ([run](/workflows/run.md), [publish](/workflows/publish.md)).
- **Lifecycle controls & triggers:** global and per-record `pause`, pre-PR
  `cancel` (unlabeling and clearing local state), post-PR `drop` and `adopt`
  for existing open PRs, and wake-aware `once`/`1h`/`3h`/`6h`/`12h`/`daily`/`weekly`
  scheduled prompts in PR or branch-only (`pr: false`) mode.
- **Local loopback Web UI:** a dark/light accessible control plane guarded by
  an ephemeral 32-byte key in the URL path, zero cookies, SHA-256 CSP, live
  modular workflow diagrams, and full setup parity with the CLI
  ([page](/modules/page.md)).

## How it is driven

The orchestrator polls ticket sources (or wakes on signed webhooks), runs
planning/hydration, and drives everything on GitHub. The worker takes tasks
from the queue and runs them. On a single-user Mac they run as one program
([How work flows](/orientation/how-work-flows.md)):

```sh
agy-orchestrator login                 # once: log in to GitHub (App device flow or --token PAT)
agy-orchestrator serve --shared-user   # holds the login, wires planner.Agy, and runs worker slots
```

On macOS, `agy-orchestrator start --shared-user` runs `serve` under `launchd`
and opens the local Web UI ([Running it](/tooling/operations.md)).

`--shared-user` acknowledges that repo setup and checks then run as the owner
(optionally narrowed with per-repo `sandbox_checks` under macOS Seatbelt). On a
Mac with a second user, `agy-worker serve --connect` runs as `agent-runner` and
reaches `agy-orchestrator serve --worker-socket` over a group-restricted Unix
domain socket ([Machine setup](/tooling/machine-setup.md)).

Each worker stage also runs by hand from a [task](/modules/task.md) file:

```sh
agy-worker run --shared-user --task examples/tasks/agy-sdlc-doc-update.json
agy-worker publish --task examples/tasks/agy-sdlc-doc-update.json
agy-worker resolve --repo agy-sdlc --pr 51
```

Under `serve --shared-user`, `planner.Agy` unconditionally handles routing,
triage, grill-me planning, and shared-checkout hydration using headless `agy`.
Without `--shared-user`, configured `models` run triage and planning through
ADK Go v2 agents on Ollama or Gemini/Vertex AI
([orchestrate](/workflows/orchestrate.md)). Signed GitHub and Jira webhooks can
trigger passes immediately ([intake](/modules/intake.md)). Cloud hosting is
designed in [Target architecture](/orientation/target-architecture.md).
