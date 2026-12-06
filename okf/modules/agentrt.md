---
type: Package
title: agentrt
description: The backend-neutral agent-turn contract, report schemas, trust checks, and worker factory interfaces shared by coding-agent runtimes.
tags: [agent, contract, schemas, trust, worker]
resource: internal/platform/agentrt
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-12-03T03:35:00Z }
---

# agentrt

`internal/platform/agentrt` defines the pure-stdlib, backend-neutral agent-turn
contract shared across worker execution ([turn](/modules/turn.md),
[run package](/modules/run.md), [worker](/modules/worker.md)), post-turn
verification ([validator](/modules/validator.md)), and agent adapters such as
[agy](/modules/agy.md) and [adk](/modules/adk.md). It links only the standard
library and non-GitHub `internal/platform/` packages (never starting processes or
importing ADK, genai, or any coding-agent implementation)
([Architecture tests](/tooling/architecture-tests.md)).

## Contract types and interfaces

- **Turn outputs and telemetry:** `Run`, `Envelope`, `Usage`, `Model`,
  `Report`, `ThreadReport`, `TurnProgress`, and `TurnOpts` represent one coding
  turn's structured outcome, cumulative or per-step token usage
  (`UsageIsTurnDelta` / `TurnDelta`), runtime label (`Run.Runtime`), neutral
  continuation and fast-fail signals (`Run.Incomplete`, `Run.IncompleteReason`,
  `Run.NonRetryable`), live step progress callbacks, soft-denied tool
  names/details, and active single-step context window (`ContextTokens`).
- **Worker slot specification (`AgentSpec`):** carries `Task`, `Config`,
  `Layout`, `Slot`, `Slots`, `ReadOnlyDirs`, and optional `CheckSandbox`
  (leaving AGY-only `Sandbox` and schema-file creation inside
  [agy](/modules/agy.md)). `AgentSpec.Model()` picks the model in order:
  `Task.Budget.Model`, `Config.Model`, or `task.DefaultModel`;
  `AgentSpec.ModelWithDefault(fallback)` substitutes a runtime-specific default
  (such as `adk.DefaultModel`) when neither task nor repo config names one.
- **Runtime interfaces:**
  - `Agent`: `RunTurn(ctx, dir, prompt, conversationID, opts) (Run, error)` and
    `Resolve(ctx, dir) (Model, error)`;
  - `ModelLister`: `Models(ctx, dir) ([]Model, error)`;
  - `PromptScopeProvider`: `PromptScope(repoconfig.Config) PromptScope`,
    supplying runtime-specific command-scope rules (`CommandScope`), read/tool
    discipline rules (`Rules`), and report-submission footer (`ReportFooter`) so
    [turn](/modules/turn.md) needs zero runtime conditionals;
  - `Factory`: `func(AgentSpec) (Agent, error)`, injected into
    [worker](/modules/worker.md) (`Worker.NewAgent`) by the CLI binaries so
    `internal/worker/` stays decoupled from any concrete agent adapter.
- **Planner, hydrator, and readiness value types:**
  - `PlanSchemaKind` (`PlanSchemaRoute`, `PlanSchemaTriage`, `PlanSchemaPlan`,
    `PlanSchemaTriagePlan`), `PlanTurnRequest` (carrying `Dir`, `ContextDir`,
    `InstructionFiles` resolved for single-repo Turn-0 preloading, schema,
    prompt, and telemetry callbacks), `PlanPromptGuidance`, and
    `PlanGuidanceProvider` let [planner](/modules/planner.md) stay 100%
    runtime-agnostic while [agy](/modules/agy.md) and [adk](/modules/adk.md)
    supply their own read-only turn runners and prompt submission instructions;
  - `MCPTurnRequest`, `MCPPromptGuidance`, and `MCPGuidanceProvider` let
    [hydrator](/modules/hydrator.md) stay 100% runtime-agnostic while
    `internal/agent/agy/mcp` and `internal/agent/adk/mcp` supply runtime-native
    Layer 2b MCP execution and prompt submission guidance;
  - `CheckStatus` (`CheckOK`, `CheckWarn`, `CheckFail`) and `CheckResult` let
    [agy](/modules/agy.md) and [adk](/modules/adk.md) return structured
    readiness results to [doctor](/modules/doctor.md) without importing
    `internal/orchestrator/doctor`.

## When a run can be trusted

`Run.Problem()` returns why a turn cannot be trusted, or `""` when it can,
labeling failures with `Run.Runtime` (defaulting to `"agent"`, with `"agy"` set
by [agy](/modules/agy.md) and `"adk"` by [adk](/modules/adk.md)), in explicit
order:

1. `Stalled > 0` (`<runtime> stalled for <d> without output`);
2. `TimedOut > 0` (`<runtime> exceeded <d> max duration`);
3. `Incomplete` (`<runtime> incomplete: <scrubbed reason>`, or `<runtime> incomplete`);
4. `ExitCode != 0` (appending `": " + detail` from `Envelope.ErrorDetail()`,
   which calls `RawErrorMessage` to extract string or `{"message": ...}` error
   payloads, collapses whitespace to one line, replaces credential matches via
   [secretscan](/modules/secretscan.md) with `[credential withheld]`, and
   bounds to `160` runes);
5. `Envelope.Status != "SUCCESS"` (scrubbing/bounding the reported status via
   the same `secretscan` helper before formatting, and likewise appending
   `": " + detail` when present);
6. missing `ConversationID`, without which a fix round would start a
   conversation that never saw the brief's rules;
7. missing `StructuredOutput`;
8. `Report.Outcome` other than `"done"` or `"blocked"` (scrubbing/bounding the
   reported outcome via the same `secretscan` helper before formatting);
9. `Envelope.Usage == nil`, without which the task's token budget cannot be
   enforced (`TotalTokens` is input plus output, with thinking counted in
   output and cache reads reported separately).

`ParseReport(raw)` decodes `Envelope.StructuredOutput` into a `Report` (empty
or `null` returns a zero `Report`). Even a trusted report is never treated as
evidence on its own: the worker and [validator](/modules/validator.md) always
verify the working tree directly ([Security](/standards/security.md)).

## The report schemas

`ReportSchema` asks for `outcome` (`done` or `blocked`), `summary`,
`files_changed`, `checks_run` and, optionally, `open_questions` and `findings`
(one `{ id, verdict, note }` per local CodeRabbit CLI finding from `F1`…, with
`verdict` one of `fixed`, `invalid`, and `needs_person`). `ResolveSchema` adds
`threads`, one `{ id, verdict, note }` per review thread (`T1`…), failing check
(`C1`…), or top-level owner pull-request comment (`P1`…), sharing the same
`findings` definition. [agy](/modules/agy.md)'s `NewFactory` writes the
selected schema to `<state>/schemas/slot-<slot>-<schema>.json` for `agy --json-schema`,
while [adk](/modules/adk.md) validates `submit_report` tool calls directly
against the schema in process. Every schema node declares its `"type"`
(including `"type": "string"` on `"enum"` properties, which Gemini's
`functionDeclaration` validator requires), and unit tests verify both schemas
stay valid and in agreement.
