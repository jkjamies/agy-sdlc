---
type: Platform-Package
title: usage
description: What the work used, summed from the task table's records, over the last 7 and 30 days by model and by repo, and over all time from each record's total, for the page and the usage command.
tags: [usage, tokens, page, cli]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/usage
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T22:00:00Z }
---

# usage

`internal/usage` sums what the work used, from the task table's records
([store](/modules/store.md)), for the page's **Usage** and
`agy-orchestrator usage` ([page](/modules/page.md),
[Running it](/tooling/operations.md)). It reads nothing itself, so both
show the same sums.

`Of(records, now)` gives:
- **The last 7 and 30 days:** every run that finished in them, then by the
  model agy resolved each run to and by repo, the most tokens first. A run
  whose result named no model is "not named". These come from the runs
  each record keeps, its last 20, so a record with more in those days
  shows only those.
- **All time:** every run counted since records kept a total, from each
  record's `Total`, which grows as each run is counted and keeps what its
  kept runs no longer hold. Nothing that clears old files touches it.

Each `Line` is the runs and their rounds, the tokens agy reports, input,
output with how much of it was thinking, and cache reads, CodeRabbit's
reviews, and how long the agent, the checks and the reviews ran. All of it
is the worker's word, as each run's result reports it, bounded as the
orchestrator counts it ([orchestrate](/workflows/orchestrate.md)).
