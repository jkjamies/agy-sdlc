---
type: Package
title: turn
description: Agent prompt assembly, headless agy turn execution, in-round continuation and soft-denial recovery, and per-conversation token-delta tracking.
tags: [worker, agy, prompts, turns, usage]
resource: internal/worker/turn
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-21T03:20:00Z }
---

# turn

`internal/worker/turn` owns prompt construction and headless [agy](/modules/agy.md)
turn execution for [run package](/modules/run.md). It links only the standard
library and `internal/platform/` packages, staying decoupled from checkout
management ([workspace](/modules/workspace.md)) and post-turn verification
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
  check/review feedback—pointing reset review turns at any staged read-only
  `DIFF-MANIFEST` embedded once in the review feedback without duplicating it
  or duplicating `FollowUp` trailers), sync sections
  (`FormatSyncSection` — noting deferred setup on conflicted merges when `HasSetup` is true — and `FormatResumeSyncSection`),
  `CheckList` (collapsing identical matrix CI failures via `GroupDuplicateChecks`), `PRCommentList`, `WriteChunkManifest` (delegating to
  `gitx.WriteChunkManifest`), `ThreadReminder`,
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
  instructions), upfront UI verification goals (`VERIFICATION-GOALS` in
  Round 1 `Brief` via embedded `prompts/verification_goals.md` when
  `Task.VerificationPlan` is non-nil) and bug-reproduction summaries/flows
  (`BUG-REPRO`, scrubbed multi-line-safely via `secretscan.RedactLines`),
  hydrated ticket context (`CONTEXT` in
  `Brief`, `ResolveBrief`, and `FixResetBrief` via `ManifestOnly: true`,
  rendering unified `Kind: "discussion"` Q&A rounds inline first with staged
  `read_file` pointers when truncated and manifest-only 1-line summaries plus
  staged `/tmp/agy-ctx-*/*.md` file paths for all other items, scrubbed per
  field via `secretscan.Found`, and omitting the fence entirely if empty),
  pull-request, denial, reset-handoff, and checkpoint report text with fresh
  130-bit random fences (`RandomFence`, stripping copies of the marker from
  input) under a single top-level `untrustedNotice` in `Brief`, `ResolveBrief`,
  and standalone `FixResetBrief` (keeping standalone `untrusted` text in
  `DenialRecovery`) and scoping checkout read, write, protected-path, and command rules
  (advertising safe quoted `grep -rn|-rl|-n [-E|-F] [-i] [-w] [-c] [-A N] [-B N] [-C N] [--] 'pattern' <path>...`
  syntax and standalone `ls` on listed worker-staged read-only directories whose
  paths use only ASCII `[A-Za-z0-9_./:@+-]` without `.git` or `.git.*` segments
  in sandboxed `command_scope.md` and `command_scope_none.md` while keeping
  unsandboxed templates free of `TreeCommandRules` commands when `UnsandboxedAgent` is set) alongside
  search-first, parallel-batched, targeted-range read-discipline guidance in
  `prompts/rules.md` (included in `Brief`, `ResumeBrief`, `ResolveBrief`, and
  `FixResetBrief`): keeping edits tightly scoped to the ticket and approved plan
  in `Brief`/`ResumeBrief`—or to pull request feedback, failing checks, and
  base-sync harmonization in `ResolveBrief` (allowing edits outside the
  original ticket or approved plan when addressing PR feedback or applying
  semantic harmonization, while leaving a clean three-way-merged tree untouched
  when none is needed)—while matching existing formatting in touched files and
  avoiding drive-by reformatting, import reordering, cleanup, or refactoring of
  untouched surrounding code; preferring built-in search and directory tools first (and
  using standalone repo-relative shell `grep -n` or `find` only when permitted
  by the command-scope rule so `UnsandboxedAgent` stays safe), preferring
  targeted `read_file` line ranges without re-reading unchanged ranges in the
  same turn, and expanding reads whenever correctness requires wider context.
- **Turn execution, continuations, and soft-denial recovery.** `Runner.ResolveModel`
  queries the active `agy` model in the task's state directory before Round 1.
  `Runner.RunRound` runs one outer round through `Agent` (`Run`, `RunTurn`, or
  `RunTurnOpts`), writes a `--- context-reset ... ---` header to
  `agent-<N>.steps.log` when `round.ContextReset` is set, handles up to `MaxContinuations` (`3`) transient-failure
  continuations with exponential backoff (`5s`, `15s`, `45s`, stopping early on
  consecutive stalls) and one soft-denial recovery turn per round when `agy`
  exits without structured output (`!res.Envelope.HasStructuredOutput()`, including
  resumed turns where `agy.Parse` cleared stale replayed `structured_output`
  after an auto-denied tool aborted the turn with empty `response` and no
  `finish` step) after an auto-denied tool call—re-including
  the aborted round's full prompt alongside randomly-fenced `DENIALS` (carrying
  both clean denied permission names and any optional `secretscan`-scrubbed,
  single-line `agy.Run.DeniedDetails` offending command/tool call entries
  strictly inside the fence, omitted when empty, while keeping `round.DeniedTools`
  as clean permission names) via
  `Prompts.DenialRecovery` so a rolled-back uncommitted turn (`step 0`) retains
  full ticket, plan, or check/review feedback context without duplicating
  `FollowUp` resolve/sync trailers—enforces
  per-turn timeouts (`Ceiling`) and remaining token budgets (`TokenCeiling`,
  passing `MaxTokens` through `RunTurnOpts`, stopping before continuations or
  denial recovery when exhausted, and returning `Outcome.TokenBudgetExceeded`
  on mid-turn cancellations), checks
  `TreeIntact` between continuations, and overwrites (never sums)
  `round.ContextTokens` and `Outcome.LastContextTokens` with the latest
  positive `res.ContextTokens` gauge across in-round continuations and
  denial-recovery turns.
- **Per-conversation token-delta tracking.** `UsageTracker` tracks cumulative
  `agy.Usage` per `conversation_id` across resumed turns on any seen
  `conversation_id` (regardless of `num_turns`, including soft-denial recovery
  and mid-turn stalls that still report `num_turns <= 1`), computing
  non-negative deltas (`Delta`, `AddDelta`, `StepDelta`, `ClampUsage`, `CounterReset`,
  `TaskUsageFromAgy`, `AddTaskUsage`) for both completed turns and live
  `step_update` callbacks. `CounterReset` checks only monotonic core counters
  (`TotalTokens`, `InputTokens`, `OutputTokens`), excluding `ThinkingTokens`
  and `CacheReadTokens` so transient dips in those fields are clamped per field
  without triggering full cumulative re-charging. When `TurnProgress.TurnDelta` is `true` (accumulated
  per-turn `step_update` usage), `StepDelta` returns clamped `TurnProgress.Usage`
  directly without subtracting cumulative `baseUsage`, keeping cumulative delta
  math for terminal `result` events (`TurnDelta == false`). When a stalled or
  timed-out turn returns fallback usage (`Run.UsageIsTurnDelta == true`),
  `Runner.recordTurn` calls `UsageTracker.AddDelta` to advance the tracked
  baseline by `prev + delta` and return `delta` so subsequent resumed turns
  neither double-count nor under-count; `Delta` falls back to charging `cur`
  directly only when `conversation_id` is unseen or a counter genuinely resets
  below its previous value.
