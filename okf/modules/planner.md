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
`StageRun`, `Triage`, `PlanResult`, and `TicketSnapshot`), either
through headless [agy](/modules/agy.md) (`planner.Agy`) in a fresh, read-only
checkout of the target repo, or as ADK Go v2 agents (`planner.Agents`) on the
[models](/modules/models.md) the config names. Both backends expose
stage-telemetry methods (`RouteStage`, `TriageStage`, `PlanStage`, plus
`GrillPlanStage` and `TargetPlanStage` on `planner.Agy`) that return a
populated `StageRun` (`Model`, input/output/thinking/cache-read token usage,
rounds, elapsed seconds, `FinishedAt`, selection reason `Why`, plus optional
nested `HydrateRun` and `HydrateOutcome` when unified post-route
shared-checkout hydration ran inside `planner.Agy.exec`; `RouteStage`
returns no run when short-circuiting on `<= 1` candidate repo) and preserve
already-produced telemetry alongside errors (validation/parsing failures,
read-only violations, or reported usage) so callers can record failed runs.

`Triage` and `Plan` are always separate modular stages across both backends:
`Triage` evaluates workability, `kind`, and `risk` on `found` records, and
`Plan` / `GrillPlan` / `TargetPlanStage` writes the implementation plan,
open questions, verified target hints, and optional upfront UI verification
plan on `triaged` records. Separating the two stages allows optional pre-plan
stages (such as bug reproduction) to sit cleanly between triage and planning
and lets `chooseModel` apply `Kind`/`Risk` model rules before planning runs.

| Step | Model | Answers with |
|---|---|---|
| `Route` | `ChooseRoute` via `StageModelWhy` (`planner.Agy`, default `task.DefaultRouteModel` `gemini-helium-high`, never consulting `repos[0].Model`) or fast (`planner.Agents`) | `repos`: the subset of configured repository names the ticket applies to (or `[]` when ambiguous) |
| `Triage` | `ChooseTriage` via `StageModelWhy` (`planner.Agy`, falling back through `Triage` → `Plan` → repo model → `Default` → `task.DefaultTriageModel` `gemini-4-neon-high`) or fast (`planner.Agents`) | `workable`, `kind` (one of bugfix, feature, docs, test, deps, refactor, other), `risk` (low, medium or high), and a `reason` for the ticket's owner—plus (`planner.Agy`) optional secret-scrubbed `notes` (up to `8 KiB`) and `relevant_files` (up to `25` regular-file paths verified against `repo.TargetBlobs(ctx, baseSHA, ...)` before discarding the triage checkout, cleared when `!workable`) bridged into planning via the unified `Kind: "triage"` context workspace, and optional `needs_ui_repro` / `repro_hypothesis` (`suspected_path`, `steps`, `expected`, `observed`, `notes`) when the repository enables `ui_verify.reproduce_bugs`. `triage.md` (and `agy_triage.md`) keeps CI workflows, local IDE/CLI agent settings (`.github/`, `.claude/`, `.gemini/`, `.cursor/`, `.vscode/`), and security/access controls unworkable (`workable: false`), while allowing in-repo review/instruction/ownership configuration changes (repo instruction files such as `AGENTS.md`/`CLAUDE.md`/`GEMINI.md`, `.agents/`, `CODEOWNERS` outside `.github/`, and `.coderabbit.yaml`/`.yml`) as `workable: true` at `high` risk since the worker and publisher hold them by default as draft PRs for owner review ([Security](/standards/security.md)) |
| `Plan` / `GrillPlan` / `TargetPlanStage` | `ChoosePlan` via `StageModelWhy` (`planner.Agy`, default `task.DefaultPlanModel` `gemini-4-neon-high`) or strong (`planner.Agents`) | `plan`: the approach, the files likely involved and how to verify (at most 300 words; hard limit 8,000 bytes; tightly scoped to the ticket without unrelated cleanup, reformatting, import reordering, or refactoring of untouched surrounding code, enforced in `plan.md` and `grill_plan.md`), plus `questions` (`planner.Agy`): up to 10 open questions (1,000 bytes each) with recommended default assumptions when genuine requirement gaps remain after reading the codebase, plus (`TargetPlanStage`) inspected `PlanBaseSHA`, up to `task.MaxPlanTargets` (`25`) verified symbol-anchored `Targets` (`path`, `blob_sha`, `symbols`, `why`), and `VerificationPlan` when the repo enables `ui_verify` (or `null` with a non-empty, secret-scrubbed `VerificationSkipReason` for tickets with no user-visible UI impact; fencing `PriorVerificationPlan` as `PRIOR-VERIFICATION` on replans, and fencing reproduced bug findings + `0400`-staged repro screenshots as `BUG-REPRO` when pre-planning reproduction succeeded). All reach the ticket or coding agent as fenced, untrusted text |

**With `planner.Agy` (`serve --shared-user`):** each `Route`, `Triage`,
`Plan` or `GrillPlan` call runs without taking a worker
`agent` slot, so incoming tickets are routed, triaged and planned concurrently
while worker slots are busy. For `RouteStage` (`agy_route.go`), when every
candidate repository has a local bare mirror (`RouteMeta` /
`RouteMetadataFromCopies` reading `gitx.Copies.RepoMetadata`), it routes with
**zero working-tree checkouts** and **`agy.NoToolsSettings()`** (all tools
disabled) from the fenced ticket, `secretscan`-redacted root identity snippets
(`REPO-SUMMARIES`, capped at 1,500 B per snippet and 12 KiB total), and
tracked regular file lists (`REPO-FILES`); if any candidate repository lacks a
cached mirror, it falls back cleanly to checking out candidate repos read-only
with `agy.ReadOnlySettings()` and `checkReadOnly`. For `Triage`, `Plan`, and
`GrillPlan`, it updates the cached bare repo copy from the
remote (serializing on `copy-<name>` via `Copies.Clone`) and clones the repo's
`base_branch` at depth 1 into a private temporary directory
`<state>/plans/<tmp>/work` (outside `--work`) with its git directory separated
at `<state>/plans/<tmp>/git` ([gitx](/modules/gitx.md)). `RouteStage` (on both
`planner.Agy` and `planner.Agents`) is completely hydration-free: it clears
`in.Context` and `in.ContextDir`, skips context staging, and omits `CONTEXT`
blocks in `fencedMessage` so unroutable tickets run on ticket metadata plus
`REPO-FILES` (and bare-mirror `REPO-SUMMARIES`) alone. On post-route `Triage`, `Plan`,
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
ticket, and the control-escaped, credential-filtered tracked file tree
(`REPO-FILES` via `repo.TrackedFiles`, `repo_files.go`, and embedded
`prompts/repo_files_section.md` / `prompts/repo_files_staged_section.md`):
repositories within `1,500` entries and `32 KiB` render completely inline with
zero disk I/O, while larger repositories on tool-enabled turns (`Triage`,
`Plan`, `GrillPlan`, `TargetPlanStage`, and checkout-fallback `RouteStage`)
spill the complete, untruncated, randomly fenced tracked file list (`0400`
`repo-tracked-files.txt` created via `O_EXCL`) into the unified `/tmp/agy-ctx-*`
context directory (exposed read-only via `agy.ReadOnlySettingsWithDirs`) and
render a complete directory overview with exact file counts plus the
`read_file` path inline (tool-free bare-mirror `RouteStage` keeps bounded
round-robin inline `REPO-FILES` with no broken `read_file` pointers)
(explicitly forbidding MCP tools `call_mcp_tool`, `list_resources` and
`read_resource`, and embedding index-first, parallel-batched, targeted-range
read-discipline guidance in `agy_triage.md` and `agy_plan.md` across repos both with and without `instruction_files`—directing
the planner to choose exact paths from `REPO-FILES` before calling `read_file`,
not guess unverified filenames, never run shell commands under
`agy.ReadOnlySettings()`, prefer targeted `read_file` line ranges without
re-reading unchanged ranges in the same turn, and expand reads whenever
correctness requires wider context), and runs a fresh headless `agy` session
(`conversationID = ""`, `Settings: agy.ReadOnlySettings()` denying
`write_file(*)`, `command(*)` and `mcp(*)` on checkout turns or
`agy.NoToolsSettings()` on bare-mirror `RouteStage`, 10-minute sliding inactivity
`Timeout` bounded by `MaxDuration = 3 * Timeout`, and per-stage `TurnOpts.MaxTokens`
ceilings via `stageMaxTokens`—`DefaultRouteMaxTokens` `250,000` for
`RouteStage`, and `DefaultTriageMaxTokens` `500,000` / `DefaultPlanMaxTokens`
`1,500,000` clamped down when the target repo's `cfg.Budget.MaxTokens` is
smaller) on the stage's model
(`ChooseRoute`, `ChooseTriage`, or `ChoosePlan` via `StageModelWhy`, falling
back to `task.DefaultRouteModel` / `task.DefaultTriageModel` /
`task.DefaultPlanModel` in `chooseModel`, [orchestrate](/workflows/orchestrate.md)),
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
(never standalone `TriageStage`), before removing the read-only planning
checkout it records `PlanBaseSHA` (`baseSHA`) and resolves any optional
`targets` entries (`path`, `symbols`, `why`, `new_file` in `planJSONSchema` and
`planVerifyJSONSchema`, guided by `agy_plan.md`) via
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
`grill_plan.md`, `agy_triage.md`, `agy_plan.md`,
`agy_plan_inspect.md`, `agy_plan_inspect_instructions.md`,
`agy_prior_inspect.md`, `agy_prior_inspect_instructions.md`,
`prior_plan_section.md`, `prior_targets_section.md`, `ticket_diff_section.md`,
`prior_ticket_section.md`),
loaded with `//go:embed`. The ticket's key, title, components, labels and text
(along with any prior draft plan `in.PriorPlan` and bounded, credential-filtered
prior target hints `in.PriorTargets` during `"plan"` steps, and any ticket-change
delta against `in.PriorTicket`) go only in the user message, inside fences (`<<<TICKET-...>>>`,
`<<<PRIOR-PLAN-...>>>`, `<<<PRIOR-TARGETS-...>>>`, `<<<TICKET-DIFF-...>>>` or
`<<<PRIOR-TICKET-...>>>`,
and `<<<CONTEXT-...>>>`) whose random markers the text can't predict, and
any copy of the marker is stripped from the untrusted text (plus optional hydrated
`in.Context` via `Agy.StageContext` staged read-only under `/tmp/agy-ctx-*`
with `agy.ReadOnlySettingsWithDirs` and removed on exit; whenever
`in.Context.HasNonOverflowAttachments()` holds, `fencedMessage` adds a 1-line
instruction directing the model to inspect staged logs or screenshots via
`read_file`). The message states once at the top that all fenced blocks are
untrusted data and not instructions to the model (rather than repeating that
notice on every block), renders `CONTEXT` via `ctxbundle.FormatPromptOpts` with
`ManifestOnly: true` (which renders unified `Kind: "discussion"` Q&A rounds
inline first with staged `read_file` pointers when truncated, while keeping all
other items manifest-only), and reiterates the
task at the end. When `in.PriorPlan` is present
during planning, prompts instruct the model to treat it
(and any fenced `PRIOR-TARGETS` hints) as the baseline draft, inspect only
repository files implicated by the owner's replies or ticket changes rather than
re-reading unchanged packages, and return a complete, updated, self-contained
`plan` and updated `targets` list. When `in.PriorTicket` differs from
`TicketSnapshot(in.Title, in.Body)`, `fencedMessage` computes a compact
line-level unified diff (`lineDiff`) inside `<<<TICKET-DIFF-...>>>`, falling
back to bounded `<<<PRIOR-TICKET-...>>>` only when the diff is larger than
`PriorTicket` (or empty), and omitting both on Q&A-only replans where the
ticket text is unchanged so unchanged ticket text is never duplicated. During
`GrillPlan`, prior owner replies in the unified `Kind: "discussion"` context
section are treated as authoritative answers so resolved questions are not asked again.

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
- **Plans (`GrillPlan` / `Plan`):** `plan` must not be empty; `questions` (when present) has blank items dropped, each item clipped at 1,000 bytes, and at most 10 items kept.

Anything else is an error, which the orchestrator retries on the next pass. A
step that keeps failing goes to a person. Reasons are cut at 1,000 bytes,
questions at 1,000 bytes each, and plans at 8,000.
