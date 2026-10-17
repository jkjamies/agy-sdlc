---
type: Platform-Package
title: store
description: The orchestrator's task table, with one record per ticket from intake to merge, every state change kept with its reason, and the states a record moves through.
tags: [state, task-table, records]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/store
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T04:36:00Z }
---

# store

`internal/store` is the [orchestrator's](/workflows/orchestrate.md) task
table. A record holds:
- the ticket and the source that found it;
- triage's kind and risk, and the plan. `Kinds` and `Risks` are what
  triage may answer, which the rules that choose a model match on;
- the model the owner picked for the ticket's runs, if they did, and why
  the task queued now got its model;
- for approval: when the ticket system recorded the request, an approval
  given on this machine, at the command line or on the page, and how often
  the ticket changed while it waited;
- the task last handed to the worker, with how often it was handed over;
- the pull request, whether it is linked on the ticket, and since when
  reading it has failed, if it is failing;
- the tokens and CodeRabbit reviews its runs have used, as their results
  report, against the repo's spend cap, with when the last counted result
  finished, so each counts once;
- each counted run, the last 20 of them, oldest first: when it finished
  and how, the model it ran on and why it got it, its rounds, its tokens by
  kind, its reviews, and how long its agent, its checks and its reviews
  ran. A result is the worker's, so the orchestrator cuts each figure to
  what a run can spend before it keeps it, each time to a day, and the
  model's names to a line; the page shows them as text;
- whether its files were pruned, some days after it finished, which leaves
  the record itself ([orchestrate](/workflows/orchestrate.md));
- `Total`, all of its counted runs summed, the dropped ones too, which
  `AddRun` adds to and nothing takes from, for all-time usage
  ([usage](/modules/usage.md));
- the last worker report applied, so one seen again, after a pass that
  saved the record but couldn't acknowledge it, isn't applied twice;
- the reason for the record's current state, and its whole history.

`Move(to, why, now)` is the only way a record changes state, and it appends
an event with the old and new states, the time and the reason. `Remark(why,
now)` appends one that leaves the state and its reason as they are, for
what the owner does to a record that stays put, such as picking its model. A reason is
cut at 1,000 bytes, since reasons quote errors and a record is read on every
pass. A record
explains itself: `agy-orchestrator list` shows each one's state and why.

The states are `found`, `triaged`, `planned`, `approval`, `queued`,
`verified`, `published`, `fixing` and `waiting`, and finally `merged`,
`closed` or `declined`. A finished record stays in the table, so its ticket
never starts again.

**The local table** is a directory, `<state>/table/`, with one JSON file per
record:
- each file is written through a temporary file and a rename;
- names are lowercased, so they behave the same on macOS file systems that
  ignore case;
- IDs must match `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`;
- `List` returns records oldest first, then by ID. A file it can't read is
  reported, and doesn't hide the other records.

Records also count the failures that send work to a person, and hold the
messages waiting to be posted ([orchestrate](/workflows/orchestrate.md)).

One orchestrator writes the table at a time, behind its lock. In the cloud the
table is Firestore ([Target architecture](/orientation/target-architecture.md)).
