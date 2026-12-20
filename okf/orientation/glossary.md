---
type: Reference
title: Glossary
description: The vocabulary used across the bundle, from task and round to lease, handoff and shared user.
tags: [glossary, vocabulary]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T04:55:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# Glossary

| Term | Meaning |
|---|---|
| **Task** | One unit of work for the worker, as a JSON file: the repo, resolved `repo_config`, base branch, risk, ticket text, plan, `plan_targets`, bounded `context`, and budget ([task](/modules/task.md)) |
| **New task (`KindNew`)** | A task that starts from the base branch and ends in a new pull request (or a direct branch commit for a `no_pr` scheduled prompt) |
| **Resolve task (`KindResolve`)** | A task that fixes review threads, failing CI checks, unedited top-level owner comments, or base-branch syncs/conflicts on an existing pull request from its current head |
| **Round** | One `agy` run inside a task plus the checks and review after it. Consecutive check-fix turns (up to `max_check_fixes`, `5` by default, reset on the optional post-review fix turn) are decoupled from the risk-tiered `0`-or-`1` local CodeRabbit CLI review pass |
| **Fix round** | One resolve task's worth of work on a pull request, ending in one commit carrying an `Agy-Round:` trailer (or `Agy-Sync:` on a 2-parent base sync). Capped per pull request (`max_rounds`, `5` by default) |
| **Brief** | The first prompt of a task. It points the agent at the repo's instruction files, states the run rules, and fences untrusted ticket/context/plan data |
| **Fence** | A random marker around untrusted text in a prompt, which the text cannot predict and therefore cannot close |
| **Hard-protected path** | A path in `protected_paths` (`.github/`, `.claude/`, `.gemini/`, `.cursor/`, `.vscode/` by default) that the agent may **never** edit because CI workflows and IDE/CLI settings execute code; any edit stops the worker immediately as `needs_human` and is refused by `publish.Push` ([repoconfig](/modules/repoconfig.md)) |
| **Review-held path** | A path in `AllHeld` (`instruction_files`, `**/CODEOWNERS`, `.agents/`, and `AlwaysHeld` `.coderabbit.yaml`/`.yml`, unless also in `protected_paths`) that the agent *may* edit when requested, but whose modification always publishes to a held `needs-human` draft PR (refused on `no_pr` schedules; `.coderabbit.yaml`/`.yml` also marks the run `unreviewed`) |
| **Instruction files** | The target repo's own agent instructions, such as `AGENTS.md`, `CLAUDE.md`, or `GEMINI.md` (classified as review-held paths by default) |
| **Work root** | `~/.agy-sdlc/work`, which holds isolated slot checkouts under `<work>/slot-<slot>/<lower(task)>`—the only checkout path `agy` may write in that slot |
| **State root** | `~/.agy-sdlc/state`, which holds git directories, outputs, archived passes, `copies/`, `plans/`, per-slot `schemas/`, and locks, out of the agent's reach |
| **Worker slot** | One of up to `max_concurrent` (`1..8`, default `3`) parallel execution slots (`slot-1`..`slot-8`), each holding its `agent-<slot>` lock and `SlotSettings` that deny sibling slots and `<state>` ([worker](/modules/worker.md)) |
| **TreeCommandRules** | The strict built-in repo-relative command allowlist (`ls`, `find`, `grep`, `mkdir`, `mv`, `rm`) granted to sandboxed worker `agy` turns, forbidding `..`, `.git`, leading `-`/`/`/`~`, symlink flags, and shell metacharacters ([agy](/modules/agy.md)) |
| **Outcome** | The worker's verdict: `ready_for_pr`, `unreviewed`, `needs_human`, `failed`, or `cancelled` ([task](/modules/task.md)) |
| **Unreviewed** | A change that passed checks without local CodeRabbit CLI coverage (`coderabbit_off`, a failed/incomplete CLI review, or an edit to `.coderabbit.yaml`/`.yml`). It opens as a held `needs-human` draft PR for the owner (whereas `low_risk` and `resolve` skips finish cleanly as `ready_for_pr`) |
| **Two-step promotion** | Separating Draft→Ready (**Step 1: `MarkReady`**, after Draft CI checks + Gate A sync settle, spending zero CodeRabbit PR usage on drafts) from Ready→Reviewer Handoff (**Step 2: `HandOffReview`**, after Ready-phase `@coderabbitai review`, optional risk-gated `@coderabbitai verify`, and checks settle) ([resolve](/workflows/resolve.md)) |
| **Base sync** | Bringing a PR branch up to date with `base_ref`—either via GitHub's update-branch API when behind cleanly or via a worker-executed 2-parent merge (`Agy-Sync:` trailer) triggered by Gate A (Draft), Gate B (bundled with fix work), Gate C (approved/strict checks), `/sync`, or merge conflicts |
| **Context hydrator** | Orchestrator-side unified post-route black-box (`HydrateAll`) combining Layer 1 deterministic native hydration (comments, linked issues/PRs, cross-source GitHub refs, HAR-scrubbed `0400` attachments) and Layer 2 opt-in read-only MCP queries (`MCPFingerprint`-gated, `500k` token cap) ([hydrator](/modules/hydrator.md)) |
| **ModelPool** | Bounded async goroutine pool (`1..8`, default `3`) inside the orchestrator that runs routing, hydration, triage, and planning off the `Tick` critical path so passes never stall on LLM calls ([orchestrate](/workflows/orchestrate.md)) |
| **Grill-me / Discussion loop** | `planner.Agy`'s `GrillPlan` step that surfaces open questions with recommended defaults alongside a draft plan, pausing in `approval` while owner replies or `/replan` comments stage on disk and accumulate in `Record.DiscussionRounds` (materialized as `Kind: "discussion"` items in the unified context workspace) until resolved or `/approve`d |
| **PlanTargets** | File paths named by the planner alongside `PlanBaseSHA`; the worker diffs them at checkout (`unchanged`, `modified`, `deleted`, `created_upstream`, `planned_new`) and fences the drift hints into `PLAN-TARGETS` |
| **Checkpoint / Continue** | Preserving a run's safe verified patch and review/conflict state across pauses or failures so `retry --continue` resumes from the saved patch (`Resume: true`) instead of starting from scratch (`retry --reset`) |
| **Question finding (`IsQuestion`)** | A speculative CodeRabbit CLI finding prefixed with `Question:`; separated from blocking fix loops into a defused `Verification questions` PR section |
| **Owner** | The person the framework works for. Their threads and unedited top-level PR comments count, their reviews reset the round cap, and their GitHub identity publishes work |
| **Review bots** | Bot reviewers whose threads count alongside the owner's, such as CodeRabbit |
| **Last word** | Whether the agent answered a thread last. A thread counts until it has, and after that only the owner's follow-up reopens it |
| **Cap** | The maximum fix rounds a pull request gets since the owner's last review (`max_rounds`, `5` by default) |
| **Handoff** | Labeling a pull request `needs-human`, assigning it to the owner, and posting why (plus macOS and Teams notifications). Automation pauses until the owner submits a new GitHub review or posts an unedited top-level PR comment |
| **Verdict** | The agent's per-item answer to a review thread, CI check, or owner comment: `fixed`, `invalid` (verified mistaken/out of scope), or `needs_person` (requires human judgment) ([publish](/workflows/publish.md)) |
| **Backed** | A thread someone other than the owner or CodeRabbit started, once it counts: the owner reacted 👍 or ❤️ or replied in it, or—for a configured teammate—CodeRabbit replied in it ([resolve](/workflows/resolve.md)) |
| **Lease** | The push precondition (`--force-with-lease` / non-existence check): a new branch must not exist yet, and a fix round lands only while the remote branch is still at the expected parent commit |
| **Adopt (push)** | Accepting a remote branch that already holds the exact tree/commit being pushed, left by a prior publish attempt that crashed before recording completion ([publish](/workflows/publish.md)) |
| **Adopt (PR)** | Taking over an existing open non-fork pull request on GitHub (`agy-orchestrator adopt OWNER/REPO#N\|URL\|ID`) or reconnecting a `dropped` record ([orchestrate](/workflows/orchestrate.md)) |
| **Pause / Cancel / Drop** | Lifecycle actions: **Pause** moves active work to `waiting` keeping plan/checkpoint/labels intact; **Cancel** (pre-PR only) unlabels `AGY`/`repo:<name>`, clears local state, and closes the record; **Drop** (post-PR only) disconnects an open PR into `dropped` for later `adopt` |
| **Scheduled prompt** | A `once`, `1h`, `3h`, `6h`, `12h`, `daily`, or `weekly` recurring prompt configured in `orchestrator.json`, running in PR mode (`pr: true`) or branch-only mode (`pr: false` on `agy/sched-<id>`) with wake-aware anti-stacking guards |
| **Shared user** | Running agent code as an OS user that can read the owner's GitHub login (`agy-worker run/serve --shared-user` or `agy-orchestrator serve --shared-user`), accepted only on a single-user Mac |
| **The owner's login** | The owner's GitHub credential—either an 8-hour renewing GitHub App device-flow token (`auth_mode: "app"`) or an opt-in fine-grained PAT (`auth_mode: "token"`)—used to act on GitHub in the owner's name ([githubauth](/modules/githubauth.md), [app](/modules/app.md)) |
| **Agent marker** | The hidden HTML comment (`<!-- agy-sdlc:agent -->`) carried by every agent PR comment (alongside action markers such as `review-asked`, `verify-asked`, `ready`, `check-`, `comment-`, and `handoff`), verified together with the owner's author login ([resolve](/workflows/resolve.md)) |
| **Record** | The orchestrator's task-table row for one ticket, scheduled prompt, or adopted pull request, tracking its state, history, PR, plan/discussion, spend, and pending notes ([store](/modules/store.md)) |
| **Stage** | Telemetry phase label on `store.Run` and usage breakdowns: `route`, `hydrate`, `triage`, `plan`, `run`, or `fix` ([usage](/modules/usage.md)) |
| **Pass** | One `agy-orchestrator tick`: collect worker and `ModelPool` results, intake tickets and due schedules, step every non-idle record, drain pending ticket/Teams notes, and prune expired finished artifacts |
| **Source** | A ticket system the orchestrator reads: GitHub Issues or Jira Cloud ([tickets](/modules/tickets.md)) |
| **Defuse** | Making untrusted text inert on GitHub: breaking `@mentions` and closing keywords with zero-width spaces, stripping `[skip ci]` brackets, neutralizing `<!--` HTML comments, and wrapping quoted blocks in code spans/fences |
