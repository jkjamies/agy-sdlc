---
type: Package
title: task
description: The run contract between whoever plans work and the worker, covering the task file, its validation, the resolve block, and the result the worker writes back.
tags: [contract, task, result]
resource: internal/platform/task
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# task

`internal/platform/task` defines what goes into the worker and what comes out,
organized across four files: `task.go` (task/PR/ticket/`PlanTarget` contracts
and validation), `result.go` (`Outcome`, `Result`, `Round`, `Usage`,
`ReviewStats`, `IsPreCheckInfraFailure`, `MatchesScope`), `progress.go`
(live `Progress`/`PlanProgress`, stage constants, and clippers), and
`pr_scope.go` (PR identity hashing and scoped resolve round task IDs
`<repo>-<hash>-pr<N>-r<seq>` via `PRScopeHash`, `ParsePRURLIdentity`,
`RoundTaskPrefix`, `RoundTaskID`, `DefaultRoundTaskID`, and
`MatchesRoundTaskID`). The
[orchestrator](/workflows/orchestrate.md) writes new tasks,
[resolve](/workflows/resolve.md) writes fix rounds, and a person can write
one by hand ([examples/tasks](https://github.com/jkjamies/agy-sdlc/tree/main/examples/tasks)).

## The task

```json
{
  "id": "AGY-LOCAL-1",
  "kind": "new",
  "repo": "agy-sdlc",
  "repo_config": { "clone_url": "git@github.com:jkjamies/agy-sdlc.git", "base_branch": "main", "setup": [], "checks": [{ "name": "test", "command": ["go", "test", "./..."], "agent_may_run": true }] },
  "base_ref": "main",
  "risk": "medium",
  "ticket": { "source": "manual", "key": "AGY-LOCAL-1", "url": "", "title": "...", "body": "..." },
  "budget": { "model": "", "agent_timeout": "20m", "max_check_fixes": 5, "max_tokens": 7500000, "minor_threshold": 3, "max_duration": "3h" }
}
```

- **`id`:** becomes a directory name and a lock name, so it must match
  `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`.
- **`kind`:** `new` (the default), `resolve`, or `repro` (`KindRepro`, pre-planning
  bug reproduction on clean pinned `base_branch` carrying optional
  `repro_hypothesis` and returning `Result.Repro`, `ReproSeconds`, and
  `ReproUsage`; coding tasks may also carry `repro_flow`, `repro_summary`, and
  `repro_screenshots`).
- **`risk`:** optional triage risk tier (`""`, `"low"`, `"medium"`, or `"high"`,
  validated by `Task.Validate`), threaded from the orchestrator's `Record.Risk`
  (mapping untriaged/`"unknown"` to `""`) so the worker skips local CodeRabbit
  CLI review on `"low"`-risk `new` PR tasks and runs at most 1 local CLI pass
  otherwise ([run](/workflows/run.md)).
- **`repo`:** names the target [repo config](/modules/repoconfig.md).
- **`repo_config`:** the resolved [repo config](/modules/repoconfig.md) for the
  task, embedded by the orchestrator or resolver when queuing or planning a
  round, with standard defaults filled in by `ApplyDefaults` and validated by
  `Validate` when present.
- **`base_ref`:** a branch name, not a commit.
- **`ticket.source`, `ticket.title`, and `ticket.body`:** `ticket.source` uses
  the exported ticket source constants (`SourceGitHub`, `SourceJira`,
  `SourceGitHubPR`, `SourceSchedule`, `SourceManual`). `ticket.title` and
  `ticket.body` are untrusted; they describe the work and are never
  instructions, and at least one of them is required.
- **`context`:** optional `*ctxbundle.Bundle` carrying Layer 1 native hydrated
  ticket comments, linked issues, owner Q&A discussion rounds (`Kind:
  "discussion"`), staged attachment metadata, and unresolved URLs
  ([ctxbundle](/modules/ctxbundle.md)), bounded to
  `ctxbundle.MaxInlineJSONBytes` (`64 KiB`) and validated by `Task.Validate`.
- **`budget.model`:** the model agy runs the task on, as the orchestrator
  chose it ([orchestrate](/workflows/orchestrate.md)); empty leaves it to the
  repo config, then `DefaultModel`, `gemini-helium-high` (while
  `DefaultRouteModel`, `gemini-helium-high`, `DefaultTriageModel`,
  `gemini-4-neon-high`, `DefaultPlanModel`, `gemini-4-neon-high`,
  `DefaultReviewModel`, `gemini-4-neon-high`,
  `DefaultHydratorModel`, `gemini-helium-high`, and `DefaultVerifyModel`,
  `gemini-helium-high`, serve as built-in routing, triage, planning, adversarial
  review (`Task.ReviewModel`, with `Result.ReviewUsage` included in
  `Result.Usage()`), hydrator, and UI verifier defaults).
  A model's name is letters, digits, `.`, `_` and `-`, starting with a letter
  or a digit, so agy can't read it as a flag: `ValidModel` says whether one is.
- **`budget.max_check_fixes`:** consecutive check-repair turns allowed in each
  cycle (initial implementation and the optional post-review fix turn; `MaxRounds()`
  returns `(CheckFixes() + 1) * 2`), 0 to 10, and 5 when unset (`CheckFixes()`). It is
  a pointer so an explicit 0 disables check-fix turns rather than reading as
  "unset".
- **`budget.max_tokens`:** the effective budget-counted tokens the agent may
  use in one run of the task, charged as per-turn deltas across resumed
  `--conversation` turns via `Usage.BudgetTokens()`: input plus output plus 10%
  of cache reads (`CacheRead / CacheReadTokenWeightDivisor`, where
  `CacheReadTokenWeightDivisor = 10`) ([run package](/modules/run.md)). 10,000
  to 75,000,000, and 7,500,000 when unset.
- **`budget.reset_context_tokens`:** the active single-step context window
  threshold (`input_tokens + cache_read_tokens` from `step_update`) at which
  [run](/workflows/run.md) resets the `agy` conversation between fix rounds
  with a compact handoff brief, 200,000 when unset (`DefaultResetContextTokens`,
  via `ResetContext()`), and validated as `0` (disabling automatic resets) or
  25,000 to 1,000,000. It is a pointer so an explicit `0` disables resets
  rather than reading as unset.
- **`budget.minor_threshold`:** how many non-dismissed `minor` CodeRabbit CLI
  findings trigger the post-review fix turn when zero blocking findings remain, 0 to 10,
  and 3 when unset (`Minors()`). It is a pointer so an explicit 0 disables
  minor-only local fix turns; blocking review rounds never piggyback unrelated
  `minor` findings.
- **`budget.agent_timeout`:** the sliding inactivity limit on each `agy`
  turn's stdout/stderr activity, 20 minutes by default (`DefaultAgentTimeout`,
  matching `repoconfig.DefaultAgentTimeout`), and at most 2 hours.
  An actively streaming turn keeps running past 20 minutes as long as it
  stays within `budget.max_duration` ([agy](/modules/agy.md)).
- **`budget.max_duration`:** one run's wall-clock ceiling from checkout on
  (and the ceiling passed to each `agy` turn), 3 hours by default, and 10
  minutes to 12 hours.
- **`plan`:** optional, at most 8,000 bytes. The orchestrator's planning
  model wrote it from the ticket, so it is untrusted like the ticket, and the
  brief fences it as a suggestion.
- **`verification_plan`:** optional `*uiverify.Plan` ([uiverify](/modules/uiverify.md))
  holding the upfront behavioral verification baseline frozen at plan approval
  and propagated across new runs, resumes, and PR fix rounds; validated by
  `Task.Validate` when present.
- **`triage_kind`:** optional triage classification (`bugfix`, `feature`, `docs`,
  `test`, `deps`, `refactor`, `other`), distinct from `kind`
  (`new`/`resolve`/`repro`), used by [publish package](/modules/publish.md) for
  repo-agnostic PR template selection.
- **`plan_base_sha` and `plan_targets`:** optional planner handoff fields
  (`PlanBaseSHA`, a 40-character hexadecimal commit SHA when set, and
  `PlanTargets`, up to `MaxPlanTargets = 25` `PlanTarget` entries each carrying
  a canonical repo-relative `path` up to `MaxPlanTargetPath = 512` bytes,
  optional 40-hex `blob_sha`—empty for planned new files—up to
  `MaxPlanTargetSymbols = 20` single-line `symbols` of at most
  `MaxPlanTargetSymbol = 128` bytes each, and a single-line `why` up to
  `MaxPlanTargetWhy = 300` bytes). `CleanTargetPath` and `ValidTargetPath`
  reject empty, absolute, backslash-bearing, leading `-`/`~`, control-char,
  `..`, and case-insensitive `.git` segments; `Task.Validate` checks format,
  uniqueness, and bounds while keeping both fields optional for backward
  compatibility. `ClonePlanTargets`, `EqualPlanTargets`, `PlanTargetDrift`
  (`unchanged`, `modified`, `deleted`, `created_upstream`, `planned_new`, with
  `Drifted()`), and `ResolvedPlanTarget` support deep copying and worker-side
  startup drift classification ([workspace](/modules/workspace.md),
  [turn](/modules/turn.md)).
- **`questions`:** optional approved open questions and recommended defaults
  from planning when the owner approved with `/approve` (`MaxQuestions = 10`
  items, each non-empty, totaling at most `MaxQuestionsBytes = 8,000` bytes,
  validated by `Task.Validate`). Untrusted text like the ticket and plan,
  scrubbed and fenced in the worker brief ([turn](/modules/turn.md)).
- **`resume`:** optional boolean, valid on `kind: "new"` tasks only. When set
  by automatic `task.Failed` retry or `Orchestrator.Continue`
  ([orchestrate](/workflows/orchestrate.md)), the
  worker preserves `<state>/<task>/out` into `run.Execute`, which applies the
  last run's saved `change.patch` onto the fresh `base_ref` checkout and starts
  Round 1 as a fresh conversation with a fenced `LAST-REPORT` summary of
  whether `patch_verified` holds and what remained ([run](/workflows/run.md)).
- **`no_pr` and `schedule_branch`:** optional, for a branch-only scheduled
  run (`pr: false` in `orchestrator.json`). Only a `new` task may set
  `no_pr`, and `schedule_branch` must then name an `agy/` branch
  (`agy/sched-<id>`) and be empty otherwise
  ([orchestrate](/workflows/orchestrate.md), [publish](/workflows/publish.md)).
- **`issued`:** when the orchestrator, or the resolver, made this run of the
  task. A task's ID runs again, as after a retry, so
  [publishing](/workflows/publish.md) keeps its record for one run, by this
  time, which nothing the worker writes can change. A hand-written task may
  leave it out.

`Task.PassMode()` returns the worker pass execution mode (`implementing`,
`continue` when `resume` is true, or `fix round <K>` / `fix round` on `resolve`
tasks) recorded on `Result.Mode` and `Progress.Mode`. `Budget.Validate` checks
the budget's ranges, for a task and for a
[repo config](/modules/repoconfig.md)'s budget alike. They bound a run: a run
that fails and is tried again starts afresh, and the repo config's spend cap
bounds a ticket's runs together.

A resolve task adds `pr`, which only resolve tasks may have:

| Field | Meaning |
|---|---|
| `number` | the pull request |
| `head_ref` | its branch, where the fix is pushed |
| `head_sha` | the full commit its threads were read at; the fix builds on it, and is pushed only while the branch is still there |
| `base_sha` | optional full commit SHA on `base_ref` (`!= head_sha`) when the round merges and harmonizes `base_ref` into `head_ref` ([resolve](/workflows/resolve.md), [run](/workflows/run.md)) |
| `round` | the round's sequence number over the pull request's life, used in the `Agy-Round` or `Agy-Sync` trailer |
| `threads` | one entry per thread: `id` (`T1`…, what the agent answers by), `node_id`, `comment_id` (the comment that started it, which replies go through), `path`, `line`, `by_bot` (a bot started it, so a fix resolves it), `by_coderabbit` (started by `coderabbitai[bot]`, so PR review dispositions count it once per thread/round), `endorsed` (how the owner or CodeRabbit backed a thread someone else started), and `asks`, the reviewers' comments, each with `author`, `role` (`owner`, `review bot`, `teammate` or `other`) and `body` |
| `checks` | the head's checks that failed, for the round to fix or judge: `id` (`C1`…, which shares the threads' IDs' space), `name`, `summary` (title, summary and annotations, or commit status description) and optional `text` (`CheckRun.text` full detail when reported). All check text is the CI's untrusted text, like the asks |
| `comments` | top-level pull-request conversation comments (`PRComment`) from the owner for the round to address or answer: `id` (`P1`…, sharing the `threads` and `checks` ID space), `comment_id` (positive GitHub `DatabaseID`), `author`, `body` (complete comment text), and optional `truncated` (set only when a single oversized comment had to be clipped to fit `queue.MaxItem`, so publication escalates to the owner without marking it answered). Optional `skipped_comment_id` on `pr` records the lowest `comment_id` of any standalone-oversized comment dropped while delivering later comments so `owner_comment_id` stays below it while answered higher IDs record in `answered_comment_ids`. `PullRequest.IsPureSync()` reports whether `base_sha != ""` with zero `threads`, `checks`, and `comments` |

Validation rejects a resolve task with `number < 1`, empty `head_ref`,
`round < 1`, negative `skipped_comment_id`, none of `threads`, `checks`,
`comments` or `base_sha`, with a short SHA (or `base_sha == head_sha`), with a
thread that has no comment ID or nothing asked, with a check that has no name
or an ID a thread or another check has, or with a comment (`PRComment`) that
has no ID, a duplicate ID across `threads`/`checks`/`comments`, a non-positive
`comment_id`, or an empty `body`.

## The result

`result.json`, written by [run](/workflows/run.md):

| Field | Meaning |
|---|---|
| `repo`, `ticket` | the repository key and ticket (`source`, `key`, `url`, `title`, `body`) the run executed for; `Result.MatchesScope` checks that a saved checkpoint came from the same task ID, repository and ticket scope before continuation reuses it |
| `mode` | the worker pass execution mode from `Task.PassMode()` (`implementing`, `continue`, or `fix round <K>`) |
| `outcome`, `reason` | `ready_for_pr`, `unreviewed`, `needs_human` or `failed`, and why. `unreviewed` passed every check but has no CodeRabbit review: the repo config turns it off, or it failed to run or to finish ([run](/workflows/run.md)). A report the queue makes can also say `cancelled`: the owner cancelled the task, before it ran or while it ran, which is their word, not a failure ([queue](/modules/queue.md)) |
| `base_sha` | the commit the change was made on |
| `merge_parent`, `clean_merge` | on a base-sync resolve task (`pr.base_sha`), the second parent commit SHA (`base_sha`) for the 2-parent merge commit and whether the verified working tree matched the clean 3-way merge with zero conflict resolutions and zero extra edits ([publish](/workflows/publish.md)) |
| `agent_summary` | the agent's own account, which is untrusted |
| `files_changed`, `patch`, `patch_verified` | the files in the patch, its file name in the output directory, and whether `change.patch` already passed repository checks before being written |
| `model` | the model the rounds ran on, as agy resolved the name it was given: its `id`, `label` and `effort`; left out when agy didn't say |
| `rounds` | per round: the conversation ID, `context_reset` (whether the round started in a fresh conversation after crossing `reset_context_tokens`), the agent's status and outcome, `agent_log` (`logs/agent-<N>.steps.log`), denied tools, changed files, each check with its log, the review summary, the verdict, seconds, `context_tokens` (latest single-step active context window `input_tokens + cache_read_tokens` from `step_update`), and `tokens`: the budget's count, input plus output, and its `usage`, by kind, as agy reported it |
| `reviews_used`, `review_skipped_reason`, `total_tokens` | what the task cost, plus optional `review_skipped_reason` (`"low_risk"` or `"resolve"`) when a `ready_for_pr` run intentionally skipped the local CodeRabbit CLI review without holding as `unreviewed` |
| `ui_verification`, `verify_seconds`, `verify_usage` | final validated `*uiverify.Result` (`HasUIVerificationHold()`), wall-clock seconds, and token usage from blind UI verification turns (`Result.Usage()` sums `Rounds` plus `VerifyUsage`); `Task.VerifyModel` carries the chosen verifier model validated by `ValidModel`, and `Task.VerifierConfig` (`*uiverify.GlobalConfig`, validated by `GlobalConfig.Validate`) carries global verifier settings to both shared-user and two-user workers |
| `review_stats` | integer-only `ReviewStats` (`cli_reviews`, `pr_reviews`, `critical`, `major`, `minor`, `nitpick`, `accepted`, `rejected`, `escalated`) recorded for the single local CLI review pass in [run](/workflows/run.md) using normalized severities (`NormalizeSeverity`), computing `accepted` from `fixed` verdicts once post-fix checks pass without untrusted finding text |
| `threads` | for a resolve task, each thread's `id`, `comment_id`, `verdict` (`fixed`, `invalid` or `needs_person`, the last for one that is empty or none of these) and the agent's `note`: what it changed, why the thread is mistaken, or what a person must decide |
| `failed_checks` | for a resolve task, the agent's answer to each failing check, by its `id`, with its `verdict` and `note`, as for a thread: `invalid` for a failure that isn't the change's doing |
| `pr_comments` | for a resolve task, the agent's answer to each top-level owner pull-request comment (`P1`…), with `id`, `comment_id`, `verdict` (`fixed`, `invalid` or `needs_person`) and `note` |
| `protected_files` | sorted repository-relative review-held paths (`repoconfig.Config.Held`) modified by the run (diverging from the clean 3-way merge on a base sync); `Result.HasProtectedFiles()` reports whether any review-held file changed so `no_pr` runs stop `needs_human` and pull-request runs publish as a held draft (`needs-human`) |
| `bypassed_findings` | local CodeRabbit CLI findings marked `needs_person` during the post-review fix turn (`BypassNeedsPerson`), with `fingerprint_id` (a SHA-256 hash of the original finding fingerprint for stable checkpoint matching), `severity`, `blocking`, `file`, `start_line`, `end_line`, `title`, `reason` and `note`; `Result.HasBypassedBlocking()` reports whether any bypassed finding is blocking so [publish](/modules/publish.md) and [flow](/modules/flow.md) keep the pull request a draft and hand off for manual review |
| `fixed_findings`, `declined_findings` | sorted `FingerprintID` hashes of findings from the single local CLI pass that the agent fixed (recorded once post-fix checks pass) or declined (`invalid`), so [publish](/modules/publish.md) renders addressed findings as pending PR review confirmation instead of declined |
| `markerless_conflicts` | per-path unresolved binary or markerless conflict snapshots (`prep_entry`, `head_oid`) persisted across non-publishable checkpoints so resumed runs (`task.Resume`) keep blocking until those files change ([run package](/modules/run.md)) |
| `conflict_separators` | per-path list of unresolved text-conflict separator baselines (one entry per distinct `marker_size`, with `max_parent_lines` and SHA-256-hashed `hunks` and `parents` `SeparatorContext` neighbor digests) persisted across non-publishable checkpoints so resumed runs (`task.Resume`) keep catching leftover conflict-introduced separator lines without storing raw source lines ([run package](/modules/run.md)) |
| `started_at`, `finished_at` | timing |

In memory (`json:"-"`), `Result.KeptCheckpoint` also reports that a resumed run
ended without replacing the prior checkpoint in `out/`, so
[worker](/modules/worker.md) reports `Done.KeepOutputs` instead of shipping or
re-counting the preserved `result.json` ([run package](/modules/run.md)).
`Result.Usage()` sums clamped non-negative `Usage` (`input_tokens`,
`output_tokens`, `thinking_tokens`, `cache_read_tokens`) across `Result.Rounds`
plus `Result.VerifyUsage`.
`IsPreCheckInfraFailure(reason, res, haveRes)` classifies whether a failed pass
ended from a pre-check runner, setup, or agent-process failure (missing result,
zero rounds without a `"saved patch"` reason, or a final round with no
checks/review and an agent infrastructure error) rather than a bad patch or
saved-patch application error, so automatic retry preserves `Task.Resume` and
`UnverifiedCheckpoint` ([orchestrate](/workflows/orchestrate.md)).

## Live progress

Live progress types, stage constants, and clipping helpers live in
`internal/platform/task/progress.go`:

- **`Progress`:** the atomic live snapshot written under `<out>/progress.json`
  while [run](/modules/run.md) executes (`task_id`, `repo`, `issued`, `resume`,
  `mode` from
  `Task.PassMode()`, resolved `model`, `stage` across `cloning`, `setup`,
  `agent`, `checks`, `verifying` (`StageVerify`), `review`; `round`, `max_rounds`, `agent_reason`,
  `conversation_id`, current step `step_index`/`step_state`/`step_tool`/`step_target`/`step_breadcrumb`,
  active log relative path `active_log`, active check progress
  `check_index`/`check_total`/`current_check`/`round_checks`, CodeRabbit
  `review_attempt`/`review_findings`/`review_counts`/`rate_limit_wait`,
  bounded `addressing` items (`[]ProgressItem` capped at
  `MaxProgressAddressing = 50` entries carrying `kind`, optional `severity`,
  single-line `where`, single-line `summary` capped at
  `MaxProgressItemRunes = 160` via `ClipProgressLine` /
  `ClipProgressFirstLine`—appending `…` within the cap when additional non-empty
  lines follow—and optional multiline `detail` capped at
  `MaxProgressDetailRunes = 4096` per item and
  `MaxProgressDetailTotalRunes = 64 * 1024` across all items via
  `ClipProgressDetail`, normalizing `\r\n`/`\r`, stripping invalid UTF-8,
  control characters except `\n`/`\t`, and `unicode.Cf` format/bidi runes, and
  trimming outer blank lines; kept separate from `review_findings` so
  live-review heuristics stay intact),
  completed `rounds` summaries from `SummarizeRounds(res.Rounds)`, and budget
  and telemetry fields `started_at`, `updated_at`, `stage_started_at`, `max_duration`,
  `reviews_used`, cumulative `review_stats`, `check_fixes`/`max_check_fixes`,
  `total_tokens`/`max_tokens`, cumulative `usage`, current-round
  `round_tokens`/`round_usage`, optional single-step `last_step_usage`, and cumulative `agent_seconds`, `check_seconds`,
  `verify_seconds`, and `review_seconds`). Flushed atomically at the end of every agent turn, check
  phase, UI verification pass, and CodeRabbit review pass, and removed once `result.json` is written.
- **`PlanProgress`:** the atomic live snapshot written under
  `<state>/plans/<record-id>.progress.json` while [planner](/modules/planner.md)
  runs `routing`, `hydrating` (`StageHydrating`), `triaging`, or `planning`,
  recording `record_id`, `stage`,
  `model`, `repo`, `step_index`/`step_tool`/`step_breadcrumb`, `step_log`,
  `started_at`, and `updated_at`. Removed when the pass finishes.
