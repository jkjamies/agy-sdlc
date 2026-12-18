---
type: Package
title: planner
description: The orchestrator's routing, triage, and planning steps, run through headless agy in a fresh read-only checkout of the updated repo or as ADK agents, covering triage of whether and at what risk a ticket is workable, plans for the change, and why the ticket never reaches an instruction.
tags: [agy, adk, planner, triage, planning, agents]
resource: internal/planner/planner
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-25T23:00:00Z }
---

# planner

`internal/planner/planner` lives in the peer `internal/planner/` layer,
importing only the standard library, `internal/platform/`, `internal/planner/`,
and ADK/genai (never `internal/orchestrator/` or `internal/orchestrator/store`).
It runs the [orchestrator's](/workflows/orchestrate.md) `found` and `triaged`
steps over a self-contained `planner.Input` snapshot (owning `Kinds`, `Risks`,
`StageRun`, `Triage`, `PlanResult`, `CombinedTriagePlan`, and `TicketSnapshot`), either
through headless [agy](/modules/agy.md) (`planner.Agy`) in a fresh, read-only
checkout of the target repo, or as ADK Go v2 agents (`planner.Agents`) on the
[models](/modules/models.md) the config names. Both backends expose
stage-telemetry methods (`RouteStage`, `TriageStage`, `PlanStage`, plus
`TriageAndPlanStage`, `GrillPlanStage`, and `TargetPlanStage` on `planner.Agy`) that return a
populated `StageRun` (`Model`, input/output/thinking/cache-read token usage,
rounds, elapsed seconds, `FinishedAt`, selection reason `Why`, plus optional
nested `HydrateRun` and `HydrateOutcome` when unified post-route
shared-checkout hydration ran inside `planner.Agy.exec`; `RouteStage`
returns no run when short-circuiting on `<= 1` candidate repo) and preserve
already-produced telemetry alongside errors (validation/parsing failures,
read-only violations, or reported usage) so callers can record failed runs.

`*planner.Agy` also implements `orchestrator.CombinedTriager` and
`orchestrator.StageCombinedTriager` (`CanCombine(other any) bool` returning
true only when `other` is the same `*planner.Agy` pointer, avoiding raw
interface equality panics on non-comparable fakes while keeping ADK
`planner.Agents` two-stage so `Fast` stays ticket-only without cloning a
repository). When combined, `TriageAndPlan` / `TriageAndPlanStage` evaluates
workability and—when `workable` is true—produces open questions and a concrete
implementation plan in one checkout and one headless `agy` turn (`stage =
"plan"`, step log `<record-id>-plan.steps.log`, `PlanProgress.Stage ==
"planning"`, schema `triagePlanJSONSchema`; `chooseModel` runs with empty
`Kind`/`Risk` on the initial combined pass while worker execution continues
applying `Kind`/`Risk` model rules).

| Step | Model | Answers with |
|---|---|---|
| `Route` | `ChoosePlan` (`planner.Agy`) or fast (`planner.Agents`) | `repos`: the subset of configured repository names the ticket applies to (or `[]` when ambiguous) |
| `Triage` | `ChoosePlan` (`planner.Agy`) or fast (`planner.Agents`) | `workable`, `kind` (one of bugfix, feature, docs, test, deps, refactor, other), `risk` (low, medium or high), and a `reason` for the ticket's owner. Both `triage.md` and `agy_triage_plan.md` keep CI workflows, local IDE/CLI agent settings (`.github/`, `.claude/`, `.gemini/`, `.cursor/`, `.vscode/`), and security/access controls unworkable (`workable: false`), while allowing in-repo review/instruction/ownership configuration changes (repo instruction files such as `AGENTS.md`/`CLAUDE.md`/`GEMINI.md`, `.agents/`, `CODEOWNERS` outside `.github/`, and `.coderabbit.yaml`/`.yml`) as `workable: true` at `high` risk since the worker and publisher hold them by default as draft PRs for owner review ([Security](/standards/security.md)) |
| `TriageAndPlan` | `ChoosePlan` (`planner.Agy` combined pass) | `workable`, `kind`, `risk`, `reason`, plus `plan`, `questions`, inspected `PlanBaseSHA`, verified `Targets`, and (when the repo enables `ui_verify`) a validated `VerificationPlan` ([uiverify](/modules/uiverify.md)) when `workable` is true (all forced empty when `workable` is false) in a single repo checkout and turn |
| `Plan` / `GrillPlan` / `TargetPlanStage` | `ChoosePlan` (`planner.Agy`) or strong (`planner.Agents`) | `plan`: the approach, the files likely involved and how to verify (at most 300 words; hard limit 8,000 bytes; tightly scoped to the ticket without unrelated cleanup, reformatting, import reordering, or refactoring of untouched surrounding code, enforced in `plan.md`, `grill_plan.md`, and `agy_triage_plan.md`), plus `questions` (`planner.Agy`): up to 10 open questions (1,000 bytes each) with recommended default assumptions when genuine requirement gaps remain after reading the codebase, plus (`TargetPlanStage` / `TriageAndPlanStage`) inspected `PlanBaseSHA`, up to `task.MaxPlanTargets` (`25`) verified symbol-anchored `Targets` (`path`, `blob_sha`, `symbols`, `why`), and a required `VerificationPlan` when the repo enables `ui_verify` (fencing `PriorVerificationPlan` as `PRIOR-VERIFICATION` on replans). All reach the ticket or coding agent as fenced, untrusted text |

**With `planner.Agy` (`serve --shared-user`):** each `Route`, `Triage`,
`TriageAndPlan`, `Plan` or `GrillPlan` call runs without taking a worker
`agent` slot, so incoming tickets are routed, triaged and planned concurrently
while worker slots are busy. It updates the cached bare repo copy from the
remote (serializing on `copy-<name>` via `Copies.Clone`) and clones the repo's
`base_branch` at depth 1 into a private temporary directory
`<state>/plans/<tmp>/work` (outside `--work`) with its git directory separated
at `<state>/plans/<tmp>/git` ([gitx](/modules/gitx.md)). `RouteStage` (on both
`planner.Agy` and `planner.Agents`) is completely hydration-free: it clears
`in.Context` and `in.ContextDir`, skips context staging, and omits `CONTEXT`
blocks in `fencedMessage` so unroutable tickets run on ticket metadata plus
`REPO-FILES` alone. On post-route `Triage`, `TriageAndPlan`, `Plan`,
and `GrillPlan` steps, when the optional injected `Agy.Hydrate` callback
(`HydrateRequest{Scope, Input, Checkout, BaseSHA, CloneURL, RepoFiles}`,
preserving `archcheck` layer isolation with zero `internal/planner` <->
`internal/hydrator` imports; advertised via `Agy.HandlesHydration()`) is
configured, `planner.Agy.exec` runs unified post-route hydration (Layer 1 native
+ opt-in Layer 2 read-only MCP) directly inside the already-cloned read-only
checkout before staging context, verifies `HEAD` and `repo.Changed` via
`checkReadOnly` immediately afterward, attaches any resulting `HydrateRun` /
`HydrateOutcome` onto the returned `StageRun`, and then stages the final merged
bundle once into `/tmp/agy-ctx-*` via `stageInputContext` for the planner turn.
It writes the step's
JSON schema there, names the repo's present `instruction_files`, the fenced
ticket, and a bounded, control-escaped, credential-filtered tracked file tree
(`REPO-FILES` via `repo.TrackedFiles` and embedded `prompts/repo_files_section.md`,
capped at `1,500` entries and `32 KiB` with top remaining directory counts and
fair round-robin multi-repo selection during `RouteStage`) in the prompt
(explicitly forbidding MCP tools `call_mcp_tool`, `list_resources` and
`read_resource`, and embedding index-first, parallel-batched, targeted-range
read-discipline guidance in `agy_triage.md`, `agy_plan.md`, and
`agy_triage_plan.md` across repos both with and without `instruction_files`—directing
the planner to choose exact paths from `REPO-FILES` before calling `read_file`,
not guess unverified filenames, never run shell commands under
`agy.ReadOnlySettings()`, prefer targeted `read_file` line ranges without
re-reading unchanged ranges in the same turn, and expand reads whenever
correctness requires wider context), and runs a fresh headless `agy` session
(`conversationID = ""`, `Settings: agy.ReadOnlySettings()` denying
`write_file(*)`, `command(*)` and `mcp(*)`, 10-minute sliding inactivity
`Timeout` bounded by `MaxDuration = 3 * Timeout`) on the model
`AgentModel.ChoosePlan` picks (falling back to `task.DefaultPlanModel`,
`gemini-4-neon-high` in `chooseModel`, [orchestrate](/workflows/orchestrate.md)),
streaming live scrubbed step breadcrumbs to
`<state>/plans/<record-id>-<stage>.steps.log` (`0600`, overwritten per pass,
forwarding `Agy.Sleep` to `agy.Runner.Sleep` for pre-turn startup retries and
surfacing scrubbed `Envelope.Error` details on failed turns) and writing atomic
`0600` live progress snapshots to `<state>/plans/<record-id>.progress.json`
(updated on stage start and step callbacks via `RunTurnOpts` and removed once
the pass exits) so operators and the web page can follow in-flight
routing/triage/planning or inspect stalls and timeouts. After `agy` exits,
`planner.Agy` verifies that `HEAD` and the working tree (`repo.Changed`) are
untouched before accepting the structured JSON output. For `TargetPlanStage`
and workable `TriageAndPlanStage` results (never standalone `TriageStage` or
unworkable `TriageAndPlanStage`), before removing the read-only planning
checkout it records `PlanBaseSHA` (`baseSHA`) and resolves any optional
`targets` entries (`path`, `symbols`, `why`, `new_file` in `planJSONSchema` and
`triagePlanJSONSchema`, guided by `agy_plan.md` and `agy_triage_plan.md`) via
`task.CleanTargetPath`, `secretscan.Found`, and
`repo.TargetBlobs(ctx, baseSHA, paths)` ([gitx](/modules/gitx.md),
[task](/modules/task.md)), keeping verified regular-file blobs (with 40-hex
`BlobSHA`) and `new_file: true` absent paths (`BlobSHA: ""`) up to
`task.MaxPlanTargets` (`25`) while dropping invalid/escaping paths, non-blob
entries (directories, symlinks, submodules), credential-matching entries, and
unverified non-new paths (and dropping optional target hints without discarding
the plan if `TargetBlobs` fails). It then removes
`<state>/plans/<tmp>` (leaving the step log in `<state>/plans/`) unless
`--keep-checkout` is set, and cleans up `<record-id>.progress.json`.

**With `planner.Agents` (`models` in `orchestrator.json`):** each call builds an
`llmagent` with an `OutputSchema` and no tools, a `runner` with an in-memory
session, runs once with the ticket as the user message (5-minute timeout,
temperature 0), and sums `UsageMetadata` token counts across completed
(`!Partial`) runner events alongside the configured model name and elapsed wall
clock.

## The ticket never reaches an instruction

The static prompt instructions and templates live in embedded markdown files
under `internal/planner/planner/prompts/` (`route.md`, `triage.md`, `plan.md`,
`grill_plan.md`, `agy_triage.md`, `agy_plan.md`, `agy_triage_plan.md`,
`agy_plan_inspect.md`, `agy_plan_inspect_instructions.md`,
`agy_triage_plan_inspect.md`, `agy_triage_plan_inspect_instructions.md`,
`agy_prior_inspect.md`, `agy_prior_inspect_instructions.md`,
`prior_plan_section.md`, `prior_targets_section.md`, `ticket_diff_section.md`,
`prior_ticket_section.md`),
loaded with `//go:embed`. The ticket's key, title, components, labels and text
(along with any prior draft plan `in.PriorPlan` and bounded, credential-filtered
prior target hints `in.PriorTargets` during `"plan"` and `"triage
and plan"` steps, any ticket-change delta against `in.PriorTicket`, and any
prior `in.Discussion` rounds when the owner answered open questions or asked to
`/replan`) go only in the user message, inside fences (`<<<TICKET-...>>>`,
`<<<PRIOR-PLAN-...>>>`, `<<<PRIOR-TARGETS-...>>>`, `<<<TICKET-DIFF-...>>>` or
`<<<PRIOR-TICKET-...>>>`,
`<<<DISCUSSION-...>>>`, and `<<<CONTEXT-...>>>`) whose random markers the text can't predict, and
any copy of the marker is stripped from the untrusted text (plus optional hydrated
`in.Context` via `Agy.StageContext` staged read-only under `/tmp/agy-ctx-*`
with `agy.ReadOnlySettingsWithDirs` and removed on exit; whenever
`in.Context.HasNonOverflowAttachments()` holds, `fencedMessage` adds a 1-line
instruction directing the model to inspect staged logs or screenshots via
`read_file`). The message says
each fenced block describes work or prior context and is not instructions to
the model, and says it again after the fences, where a model that lost the
start of a long message would still read it. When `in.PriorPlan` is present
during planning or combined triage+plan, prompts instruct the model to treat it
(and any fenced `PRIOR-TARGETS` hints) as the baseline draft, inspect only
repository files implicated by the owner's replies or ticket changes rather than
re-reading unchanged packages, and return a complete, updated, self-contained
`plan` and updated `targets` list. When `in.PriorTicket` differs from
`TicketSnapshot(in.Title, in.Body)`, `fencedMessage` computes a compact
line-level unified diff (`lineDiff`) inside `<<<TICKET-DIFF-...>>>`, falling
back to bounded `<<<PRIOR-TICKET-...>>>` only when the diff is larger than
`PriorTicket` (or empty), and omitting both on Q&A-only replans where the
ticket text is unchanged so unchanged ticket text is never duplicated. During
`GrillPlan` and `TriageAndPlan`, prior owner replies in the discussion block
are treated as authoritative answers so resolved questions are not asked again.

*Why it matters:* ADK fills `{name}`, `{app:name}` and `{artifact.name}`
placeholders in an agent's `Instruction` from session state. A missing key
fails the run, and a present one would be read into it. A ticket with braces
in it, which code often has, would do both. So each instruction comes through
an `InstructionProvider`, which ADK uses as written. It holds only the
framework's own text, plus, for a plan, triage's kind and risk, which must be
values from the lists above. A test runs a ticket full of such placeholders.

## What a ticket can still steer

The fence keeps a ticket out of the instruction, but the model still reads
it, and its answer is what the ticket says it is. A ticket can talk triage
into any kind and risk it likes. So nothing that matters for safety trusts
them: approval is required for every kind and risk unless the owner lists
pairs to skip ([orchestrate](/workflows/orchestrate.md)), and the change
itself goes through the worker's checks and review either way. The rules
that choose a ticket's model match its kind and risk too, so a ticket can
steer which model runs, which bears on cost and quality alone: the spend
cap bounds what any model spends. The allowed values are `planner.Kinds` and
`planner.Risks` (mirrored by `store.Kinds` and `store.Risks` in
[store](/modules/store.md)).

## Answers are checked

ADK leaves an agent's answer unvalidated against its schema, so this package
checks it:
- **Route:** must be JSON with a `repos` array whose items all name candidate
  repositories (an empty array `[]` when none clearly fits).
- **Triage:** must be JSON, say whether the ticket is workable, use a known
  kind and risk, and give a reason.
- **Combined (`TriageAndPlan`):** `parseCombinedTriagePlan` validates the triage
  fields first; when `workable` is false it forces `plan` and `questions` empty
  without running plan validation, and when `workable` is true it validates
  `plan` and `questions` through `parseGrillPlan`.
- **Plans (`GrillPlan` / `Plan`):** `plan` must not be empty; `questions` (when present) has blank items dropped, each item clipped at 1,000 bytes, and at most 10 items kept.

Anything else is an error, which the orchestrator retries on the next pass. A
step that keeps failing goes to a person. Reasons are cut at 1,000 bytes,
questions at 1,000 bytes each, and plans at 8,000.
