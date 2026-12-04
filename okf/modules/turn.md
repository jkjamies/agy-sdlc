---
type: Package
title: turn
description: Agent prompt assembly, backend-neutral agentrt turn execution, in-round continuation and soft-denial recovery, and per-conversation token-delta tracking.
tags: [worker, agy, prompts, turns, usage]
resource: internal/worker/turn
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-21T03:20:00Z }
---

# turn

`internal/worker/turn` owns prompt construction and backend-neutral
[agentrt](/modules/agentrt.md) turn execution for
[run package](/modules/run.md). It links only the standard library and
non-GitHub `internal/platform/` packages (never `internal/agent/*`), staying
decoupled from concrete agent adapters ([agy](/modules/agy.md), [adk](/modules/adk.md)), checkout
management ([workspace](/modules/workspace.md)), and post-turn verification
([validator](/modules/validator.md)).

## Responsibilities

- **Embedded prompt templates and untrusted-text fencing.** Static prompt
  instructions and templates live under `internal/worker/turn/prompts/` loaded
  via `//go:embed`. `Prompts` builds Round 1 briefs (`Brief`, `ResumeBrief`,
  `ResolveBrief`), between-round reset handoffs (`FixResetBrief` using
  `prompts/fix_reset.md`, `RoundNote`, and `FixResetInput`—combining the base
  brief with randomly fenced, credential-scrubbed rolling history of up to 3
  prior rounds clipped to 2 KiB, up to 200 escaped changed file paths, prior
  `KindResolve` thread verdicts/notes clipped to 4 KiB, and failing
  check/review feedback without duplicating `FollowUp` trailers), sync sections
  (`FormatSyncSection`, `FormatResumeSyncSection`),
  `CheckList`, `PRCommentList`, `WriteChunkManifest`, `ThreadReminder`,
  `SyncReminder`, `ContinuationText`, `DenialRecovery`, and idempotent
  `FollowUp`, wrapping all untrusted
  ticket, plan, planner target hints (`PLAN-TARGETS` in Round 1 `Brief` only via
  `Prompts.PlanTargets` and embedded `prompts/plan_targets.md`,
  `prompts/plan_targets_unsandboxed.md`, and
  `prompts/plan_targets_header_{same,drifted,unchanged,drifted_no_sha}.md`,
  scrubbed with `secretscan.Found`,
  control-escaped via `gitx.EscapePath`, carrying per-target drift status,
  optional `PlanBaseSHA -> CurrentBaseSHA` summary, and sandbox-safe guidance
  treating hints as non-authoritative starting points—omitted from `ResolveBrief`
  and `FixResetBrief`), approved open questions and recommended defaults
  (`APPROVED-DEFAULTS` in Round 1 `Brief` via embedded
  `prompts/approved_defaults.md` when `Task.Questions` is non-empty,
  numbered, per-item scrubbed via `secretscan.Found`, clipped to
  `MaxQuestions = 8 KiB`, and subordinate to the ticket and repository
  instructions), hydrated ticket context (`CONTEXT` in `Brief` and
  `ResolveBrief`, scrubbed per field via `secretscan.Found` and naming any
  worker-staged `/tmp/sdlc-ctx-*` attachment paths), discussion, pull-request, denial, reset-handoff, and checkpoint report text with fresh
  130-bit random fences (`RandomFence`, stripping copies of the marker from
  input) and scoping checkout edit-scope (`prompts/rules.md`: tightly scoped to
  the ticket and approved plan in `Brief`/`ResumeBrief`, or to pull request
  feedback, failing checks, and base-sync harmonization in `ResolveBrief`—allowing
  edits outside the original ticket or approved plan when addressing PR feedback
  or applying semantic harmonization while leaving clean three-way-merged trees
  untouched when none is needed—while matching existing formatting in touched
  files and avoiding drive-by reformatting, import reordering, cleanup, or
  refactoring of untouched surrounding code), read, write, protected-path,
  command, read/tool-discipline, and report-submission rules via `Prompts.Scope`
  (populated from `agentrt.PromptScopeProvider` when implemented by the injected
  agent—so [agy](/modules/agy.md) injects its sandboxed or unsandboxed shell
  command rules and raw-JSON footer while [adk](/modules/adk.md) injects typed
  `os.Root` tool rules, `run_check`, and `submit_report` guidance—with default
  embedded templates used as fallback when `Scope` fields are empty).
- **Turn execution, continuations, and soft-denial recovery.** `Runner.ResolveModel`
  queries the active agent's model in the task's state directory before Round 1.
  `Runner.RunRound` runs one outer round through `Agent.RunTurn`, writes a `--- context-reset ... ---` header to
  `agent-<N>.steps.log` when `round.ContextReset` is set, handles up to `MaxContinuations` (`3`) transient-failure
  or `res.Incomplete` continuations with exponential backoff (`5s`, `15s`, `45s`, stopping early on
  consecutive stalls and skipping continuations immediately when `res.NonRetryable` is set) and one soft-denial recovery turn per round when an agent
  exits without structured output after an auto-denied tool call—re-including
  the aborted round's full prompt alongside randomly-fenced `DENIALS` (carrying
  both clean denied permission names and any optional `secretscan`-scrubbed,
  single-line `agentrt.Run.DeniedDetails` offending command/tool call entries
  strictly inside the fence, omitted when empty, while keeping `round.DeniedTools`
  as clean permission names) via
  `Prompts.DenialRecovery` so a rolled-back uncommitted turn (`step 0`) retains
  full ticket, plan, or check/review feedback context without duplicating
  `FollowUp` resolve/sync trailers—enforces
  per-turn timeouts (`Ceiling`) and token/time budgets, checks
  `TreeIntact` between continuations, and overwrites (never sums)
  `round.ContextTokens` and `Outcome.LastContextTokens` with the latest
  positive `res.ContextTokens` gauge across in-round continuations and
  denial-recovery turns.
- **Per-conversation token-delta tracking.** `UsageTracker` tracks cumulative
  `agentrt.Usage` per `conversation_id` across resumed turns on any seen
  `conversation_id` (regardless of `num_turns`, including soft-denial recovery
  and mid-turn stalls that still report `num_turns <= 1`), computing
  non-negative deltas (`Delta`, `AddDelta`, `StepDelta`, `ClampUsage`, `CounterReset`,
  `TaskUsageFromAgy`, `AddTaskUsage`) for both completed turns and live
  `step_update` callbacks. When `TurnProgress.TurnDelta` is `true` (accumulated
  per-turn `step_update` usage), `StepDelta` returns clamped `TurnProgress.Usage`
  directly without subtracting cumulative `baseUsage`, keeping cumulative delta
  math for terminal `result` events (`TurnDelta == false`). When a stalled or
  timed-out turn returns fallback usage (`Run.UsageIsTurnDelta == true`),
  `Runner.recordTurn` calls `UsageTracker.AddDelta` to advance the tracked
  baseline by `prev + delta` and return `delta` so subsequent resumed turns
  neither double-count nor under-count; `Delta` falls back to charging `cur`
  directly only when `conversation_id` is unseen or a counter genuinely resets
  below its previous value.
