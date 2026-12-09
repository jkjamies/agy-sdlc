---
type: Package
title: usage
description: What the work used, ticket and record outcomes, and pull request outcomes, summed from the task table's records, over the last 7 and 30 days and all time by model, by repo and by stage, plus record outcomes and deduplicated pull request totals and activity, for the page and the usage command.
tags: [usage, tokens, prs, page, cli]
resource: internal/orchestrator/usage
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T22:00:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# usage

`internal/orchestrator/usage` sums what the work used and how pull requests fared, from the
task table's records ([store](/modules/store.md)), for the page's **Usage** and
`agy-orchestrator usage` ([page](/modules/page.md),
[Running it](/tooling/operations.md)). It makes no network calls and reads
nothing itself, so both show the same sums.

`Of(records, now)` gives:
- **The last 7 and 30 days:** every run (`route`, `hydrate`, `triage`, `plan`,
  `run`, `fix`)
  whose completion or live checkpoint timestamp (`FinishedAt`, falling back to
  `Issued` when `InProgress` has no checkpoint timestamp yet) falls in the window,
  so checkpointed `InProgress` worker runs appear immediately and settle in place
  through `UpsertRun` without double-counting once finalized, broken down by stage (`ByStage`, most tokens
  first), by the model resolved for each run (`ByModel`, with unnamed models
  shown as `"not named"`), and by repo (`ByRepo`), alongside timestamped
  pull request CodeRabbit review events (`Record.PRReviews`, used for
  unattributed PR telemetry or evicted runs) folded into `Line.ReviewStats` on
  `All` and `ByRepo` (leaving `ByModel` and `ByStage` scoped to run-attributed
  stats, where dispositions matched to a kept resolve `Run` by
  `AddPRReviewStats` follow that run's `FinishedAt` window), plus windowed
  ticket/record outcomes (`Records` and `RecordsByRepo` counting terminal
  `Finished`, `Merged`, `Closed`, and `Declined` records whose latest
  terminal-stretch entry in `History`, or `Updated` fallback, falls inside the
  window, sorted by `Finished` desc, `Merged` desc, `Repo` asc) and windowed
  pull request activity (`Opened` and `Merged` overall and `PRByRepo`). These
  run sums come from the runs each record keeps, its last 20.
- **All time:** every run and GitHub PR CodeRabbit review counted since records kept totals, from each
  record's `Total` (`AllTime` and `AllTimeByRepo`, grouped by repo, including records with `Total.ReviewStats.HasActivity()` even before a worker run finishes) and its persisted `TotalByModel` and `TotalByStage` maps (`AllTimeByModel`, normalizing `""` to `"not named"`, and `AllTimeByStage`, normalizing `""` to `store.StageRun`, skipping zero-activity entries and sorted most tokens first, then key—with no runtime fallback to `Record.Runs` when the maps are empty), which grow
  as each run or PR review event is counted and keep what its kept runs or pruned `prs/` state no longer hold. Nothing
  that clears old files touches them.
- **Tickets and records (`Summary.Records`):** accounts for every tracked
  `store.Record` regardless of whether a GitHub PR was opened (`PR == 0`),
  reconciling 1:1 with the Work board's finished total (`DoneTotal` / Archive) ([page](/modules/page.md)):
  `Done` equals `Merged` + `Closed` + `Declined`, `OpenPR` counts `published`
  records and `dropped` records whose final transition was not from `waiting`,
  and `Active` counts all remaining non-final records (including `dropped` out
  of `waiting`, classified via `DroppedFromNeeds` shared with [page](/modules/page.md)). Reports `Total`, `Done`, `Merged`, `Closed`, `Declined`,
  `OpenPR`, and `Active` overall and in `ByRepo` (grouped case-insensitively
  with `"unrouted"` fallback, sorted by `Total` desc, `Done` desc, `Repo` asc).
- **Pull requests (`Summary.PR`):** derived from records with `PR > 0` (excluding
  branch-only `NoPR` schedule runs where `PR == 0`), deduplicated by
  `(strings.ToLower(Repo), PR)` so dropped and re-adopted pull requests never
  double-count. Across matching records, effective status is `Merged` if any
  record reached `merged`, else `Open` if any is `published`, `fixing`,
  `waiting`, or `dropped`, else `Closed`; `Opened` timestamp comes from the
  earliest `published` transition (or `waiting`/`fixing` fallback with `PR > 0`,
  then `Created`/`Updated`), and `Merged` timestamp from the earliest `merged`
  transition across matching `Merged` records (falling back to their earliest
  `Updated` only when no matching `Merged` record has an explicit `merged`
  transition). Reports all-time `Total`, `Merged`, `Open`, and `Closed` counts
  overall and `ByRepo`.

Each `Line` is the runs and their rounds, the tokens reported (`Input`,
`Output` with how much of it was `Thinking`, and `CacheRead`), structured
`ReviewStats` (`CLIReviews` as the headline CLI review count, `PRReviews`,
normalized finding severities, and `Accepted`/`Rejected`/`Escalated`
dispositions), and how long the agent, the checks and the reviews ran. All of
it is each stage's or worker's reported usage or deduplicated GitHub telemetry,
bounded as the orchestrator counts it ([orchestrate](/workflows/orchestrate.md)).
