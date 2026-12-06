---
type: Package
title: planner
description: The orchestrator's runtime-agnostic routing, triage, grill-me, and planning steps over a read-only checkout via TurnRunner DI, covering prompt fencing, verified target hints, and output validation.
tags: [agy, adk, planner, triage, planning, agents]
resource: internal/planner/planner
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-25T23:00:00Z }
---

# planner

`internal/planner/planner` lives in the peer `internal/planner/` layer and is
100% runtime-agnostic: it imports only the standard library and non-GitHub
`internal/platform/` packages (zero `internal/agent/*`, ADK, `genai`, or
`internal/orchestrator/*` imports, held by
[Architecture tests](/tooling/architecture-tests.md)). It runs the
[orchestrator's](/workflows/orchestrate.md) `found` and `triaged` steps over a
self-contained `planner.Input` snapshot (owning `Kinds`, `Risks`, `StageRun`,
`Triage`, `PlanResult`, `CombinedTriagePlan`, and `TicketSnapshot`) through a
single unified `*planner.Planner` powered by a consumer-owned `TurnRunner`
interface (`RunPlanTurn(ctx, agentrt.PlanTurnRequest) (agentrt.Run, error)`).
`cmd/orchestrator` injects either [agy](/modules/agy.md)'s `agy.PlanRunner` or
[adk](/modules/adk.md)'s `adk.PlanRunner` based on `runtime.plan`
(`runtime.default` when omitted).

`*planner.Planner` implements every orchestrator planner interface (`Router`,
`StageRouter`, `Triager`, `StageTriager`, `CombinedTriager`,
`StageCombinedTriager`, `Planner`, `StagePlanner`, `Griller`, `StageGriller`,
`StageTargetGriller`). Stage-telemetry methods (`RouteStage`, `TriageStage`,
`TriageAndPlanStage`, `PlanStage`, `GrillPlanStage`, and `TargetPlanStage`)
return a populated `StageRun` (`Model`, input/output/thinking/cache-read token
usage, rounds, elapsed seconds, `FinishedAt`, and selection reason `Why`;
`RouteStage` returns no run when short-circuiting on `<= 1` candidate repo) and
preserve already-produced telemetry alongside errors (validation/parsing
failures, read-only violations, or reported usage) so callers can record failed
runs. `CanCombine(other any) bool` returns true only when `other` is the same
`*planner.Planner` pointer, avoiding raw interface equality panics on
non-comparable fakes. When combined, `TriageAndPlan` / `TriageAndPlanStage`
evaluates workability and—when `workable` is true—produces open questions, a
concrete implementation plan, and verified target hints in one checkout and one
turn (`stage = "plan"`, step log `<record-id>-plan.steps.log`,
`PlanProgress.Stage == "planning"`, schema `triagePlanJSONSchema`).

| Step | Model | Answers with |
|---|---|---|
| `Route` | `ChoosePlan` | `repos`: the subset of configured repository names the ticket applies to (or `[]` when ambiguous) |
| `Triage` | `ChoosePlan` | `workable`, `kind` (one of bugfix, feature, docs, test, deps, refactor, other), `risk` (low, medium or high), and a `reason` for the ticket's owner |
| `TriageAndPlan` | `ChoosePlan` | `workable`, `kind`, `risk`, `reason`, plus `plan`, `questions`, inspected `PlanBaseSHA`, and verified `Targets` when `workable` is true (all forced empty when `workable` is false) in a single repo checkout and turn |
| `Plan` / `GrillPlan` / `TargetPlanStage` | `ChoosePlan` | `plan`: the approach, the files likely involved and how to verify (at most 300 words; hard limit 8,000 bytes; tightly scoped to the ticket without unrelated cleanup, reformatting, import reordering, or refactoring of untouched surrounding code, enforced in `grill_plan.md` and `inspect_triage_plan.md`), plus `questions`: up to 10 open questions (1,000 bytes each) with recommended default assumptions when genuine requirement gaps remain after reading the codebase, plus (`TargetPlanStage` / `TriageAndPlanStage`) inspected `PlanBaseSHA` and up to `task.MaxPlanTargets` (`25`) verified symbol-anchored `Targets` (`path`, `blob_sha`, `symbols`, `why`). All reach the ticket or coding agent as fenced, untrusted text |

**Shared read-only checkout orchestration:** each `Route`, `Triage`,
`TriageAndPlan`, `Plan`, or `GrillPlan` call runs without taking a worker
`agent` slot, so incoming tickets are routed, triaged, and planned concurrently
while worker slots are busy. `*planner.Planner` updates the cached bare repo
copy from the remote (serializing on `copy-<name>` via `Copies.Clone`) and
clones the repo's `base_branch` at depth 1 into a private temporary directory
`<state>/plans/<tmp>/work` (outside `--work`) with its git directory separated
at `<state>/plans/<tmp>/git` ([gitx](/modules/gitx.md)). It stages any hydrated
attachments read-only via `StageContext` (under `/tmp/sdlc-ctx-*`, cleaned on
exit), builds a bounded, control-escaped, credential-filtered tracked file tree
(`REPO-FILES` via `repo.TrackedFiles` and embedded
`prompts/repo_files_section.md`, capped at `1,500` entries and `32 KiB` with
top remaining directory counts and fair round-robin multi-repo selection during
`RouteStage`), queries the injected runner's optional
`agentrt.PlanGuidanceProvider` (`ToolRules`, `ReadDiscipline`, `Submit`, and
`Reminder` so ADK instructs the model to call `submit_route` / `submit_triage`
/ `submit_plan` / `submit_triage_plan` with `read_file`/`list_dir`/`grep_search`
while AGY instructs raw JSON schema output with MCP forbidden), resolves
present `cfg.InstructionFiles` safely via `presentInstructions`
(`repoconfig.ResolveInstructionFiles`) and threads them into
`agentrt.PlanTurnRequest.InstructionFiles` on single-repo stages (leaving
multi-repo `RouteStage` empty), and executes
one read-only turn (`DefaultTimeout = 10m`) on the runtime-scoped model
`AgentModel.ChoosePlan` picks ([orchestrate](/workflows/orchestrate.md)),
streaming live scrubbed step breadcrumbs to
`<state>/plans/<record-id>-<stage>.steps.log` (`0600`, overwritten per pass)
and writing atomic `0600` live progress snapshots to
`<state>/plans/<record-id>.progress.json` (updated on stage start and
`OnProgress` callbacks and removed once the pass exits). After the turn
returns, `checkReadOnly` verifies that `HEAD` and the working tree
(`repo.Changed`) are untouched before accepting the structured JSON output. For
`TargetPlanStage` and workable `TriageAndPlanStage` results (never standalone
`TriageStage` or unworkable `TriageAndPlanStage`), before removing the
read-only checkout it records `PlanBaseSHA` (`baseSHA`) and resolves optional
`targets` entries via `task.CleanTargetPath`, `secretscan.Found`, and
`repo.TargetBlobs(ctx, baseSHA, paths)` ([gitx](/modules/gitx.md),
[task](/modules/task.md)), keeping verified regular-file blobs (with 40-hex
`BlobSHA`) and `new_file: true` absent paths (`BlobSHA: ""`) up to
`task.MaxPlanTargets` (`25`) while dropping invalid/escaping paths, non-blob
entries (directories, symlinks, submodules), credential-matching entries, and
unverified non-new paths (and dropping optional target hints without discarding
the plan if `TargetBlobs` fails). It then removes `<state>/plans/<tmp>`
(leaving the step log in `<state>/plans/`) unless `--keep-checkout` is set, and
cleans up `<record-id>.progress.json`.

## The ticket never reaches an instruction

The static prompt instructions and templates live in neutral embedded markdown
files under `internal/planner/planner/prompts/` (`route.md`, `triage.md`,
`grill_plan.md`, `inspect_triage.md`, `inspect_plan.md`,
`inspect_triage_plan.md`, `inspect_plan_fresh.md`,
`inspect_plan_fresh_instructions.md`, `inspect_triage_plan_fresh.md`,
`inspect_triage_plan_fresh_instructions.md`, `inspect_prior.md`,
`inspect_prior_instructions.md`, `prior_plan_section.md`,
`prior_targets_section.md`, `ticket_diff_section.md`,
`prior_ticket_section.md`, `repo_files_section.md`), loaded with `//go:embed`.
The ticket's key, title, components, labels, and text (along with any prior
draft plan `in.PriorPlan` and bounded, credential-filtered prior target hints
`in.PriorTargets` during `"plan"` and `"triage and plan"` steps, any
ticket-change delta against `in.PriorTicket`, and any prior `in.Discussion`
rounds when the owner answered open questions or asked to `/replan`) go only in
the user prompt, inside fences (`<<<TICKET-...>>>`, `<<<PRIOR-PLAN-...>>>`,
`<<<PRIOR-TARGETS-...>>>`, `<<<TICKET-DIFF-...>>>` or `<<<PRIOR-TICKET-...>>>`,
`<<<DISCUSSION-...>>>`, `<<<CONTEXT-...>>>`, and `<<<REPO-FILES-...>>>`) whose
random markers the text can't predict, and any copy of the marker is stripped
from the untrusted text. The message says each fenced block describes work or
prior context and is not instructions to the model, and says it again after the
fences via the runner's `Reminder`, where a model that lost the start of a long
message would still read it. When `in.PriorPlan` is present during planning or
combined triage+plan, prompts instruct the model to treat it (and any fenced
`PRIOR-TARGETS` hints) as the baseline draft, inspect only repository files
implicated by the owner's replies or ticket changes rather than re-reading
unchanged packages, and return a complete, updated, self-contained `plan` and
updated `targets` list. When `in.PriorTicket` differs from
`TicketSnapshot(in.Title, in.Body)`, `fencedMessage` computes a compact
line-level unified diff (`lineDiff`) inside `<<<TICKET-DIFF-...>>>`, falling
back to bounded `<<<PRIOR-TICKET-...>>>` only when the diff is larger than
`PriorTicket` (or empty), and omitting both on Q&A-only replans where the
ticket text is unchanged. During `GrillPlan` and `TriageAndPlan`, prior owner
replies in the discussion block are treated as authoritative answers so
resolved questions are not asked again.

*Why it matters:* ADK fills `{name}`, `{app:name}`, and `{artifact.name}`
placeholders in an agent's `Instruction` from session state. A missing key
fails the run, and a present one would be read into it. A ticket with braces in
it, which code often has, would do both. So [adk](/modules/adk.md)'s
`PlanRunner` supplies its static system instruction exclusively through an
`InstructionProvider` (which ADK uses verbatim) and passes the entire fenced
planner prompt only as the user message. A test runs a ticket full of such
placeholders.

## What a ticket can still steer

The fence keeps a ticket out of the instruction, but the model still reads it,
and its answer is what the ticket says it is. A ticket can talk triage into any
kind and risk it likes. So nothing that matters for safety trusts them:
approval is required for every kind and risk unless the owner lists pairs to
skip ([orchestrate](/workflows/orchestrate.md)), and the change itself goes
through the worker's checks and review either way. The rules that choose a
ticket's model match its kind and risk too, so a ticket can steer which model
runs, which bears on cost and quality alone: the spend cap bounds what any
model spends. The allowed values are `planner.Kinds` and `planner.Risks`
(mirrored by `store.Kinds` and `store.Risks` in [store](/modules/store.md)).

## Answers are checked

No runtime's structured output is trusted unvalidated, so this package checks
it before returning:
- **Route:** must be JSON with a `repos` array whose items all name candidate
  repositories (an empty array `[]` when none clearly fits).
- **Triage:** must be JSON, say whether the ticket is workable, use a known
  kind and risk, and give a reason.
- **Combined (`TriageAndPlan`):** `parseCombinedTriagePlanWithTargets`
  validates the triage fields first; when `workable` is false it forces `plan`,
  `questions`, and `targets` empty without running plan validation, and when
  `workable` is true it validates `plan`, `questions`, and optional `targets`.
- **Plans (`GrillPlan` / `Plan` / `TargetPlanStage`):** `plan` must not be
  empty; `questions` (when present) has blank items dropped, each item clipped
  at 1,000 bytes, and at most 10 items kept.

Anything else is an error, which the orchestrator retries on the next pass. A
step that keeps failing goes to a person. Reasons are cut at 1,000 bytes,
questions at 1,000 bytes each, and plans at 8,000.
