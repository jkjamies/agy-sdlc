---
type: Platform-Package
title: triage
description: The orchestrator's two judgement steps as ADK agents, covering triage of whether and at what risk a ticket is workable, plans for the change, and why the ticket never reaches an instruction.
tags: [adk, triage, planning, agents]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/triage
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T00:37:16Z }
---

# triage

`internal/triage` runs the [orchestrator's](/workflows/orchestrate.md)
`found` and `triaged` steps as ADK Go v2 agents, on the [models](/modules/models.md)
the config names.

| Step | Model | Answers with |
|---|---|---|
| `Triage` | fast | `workable`, `kind` (one of bugfix, feature, docs, test, deps, refactor, other), `risk` (low, medium or high), and a `reason` for the ticket's owner |
| `Plan` | strong | `plan`: the approach, the files likely involved and how to verify. The model is asked for at most 300 words; the hard limit is 8,000 bytes. It reaches the coding agent as fenced, untrusted text |

Each call builds an `llmagent` with an `OutputSchema` and no tools, a
`runner` with an in-memory session, and runs once with the ticket as the user
message. It has a 5-minute timeout and a temperature of 0.

## The ticket never reaches an instruction

The ticket's key, title and text go only in the user message, inside a fence
whose random marker the text can't predict, and any copy of the marker is
stripped from the ticket. The message says the ticket describes work and is
not instructions to the model, and says it again after the fence, where a
model that lost the start of a long message would still read it.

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
cap bounds what any model spends. The kinds and risks are the store's
`Kinds` and `Risks` ([store](/modules/store.md)).

## Answers are checked

ADK leaves an agent's answer unvalidated against its schema, so this package
checks it:
- **Triage:** must be JSON, say whether the ticket is workable, use a known
  kind and risk, and give a reason.
- **Plans:** must not be empty.

Anything else is an error, which the orchestrator retries on the next pass. A
step that keeps failing goes to a person. Reasons are cut at 1,000 bytes and
plans at 8,000.
