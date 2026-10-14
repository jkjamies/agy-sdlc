---
type: Platform-Package
title: triage
description: The orchestrator's two judgement steps as ADK agents, covering triage of whether and at what risk a ticket is workable, plans for the change, and why the ticket never reaches an instruction.
tags: [adk, triage, planning, agents]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/triage
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T23:09:00Z }
---

# triage

`internal/triage` runs the [orchestrator's](/workflows/orchestrate.md)
`found` and `triaged` steps as ADK Go v2 agents, on the [models](/modules/models.md)
the config names.

| Step | Model | Answers with |
|---|---|---|
| `Triage` | fast | `workable`, `kind` (one of bugfix, feature, docs, test, deps, refactor, other), `risk` (low, medium or high), and a `reason` for the ticket's owner |
| `Plan` | strong | `plan`, at most 300 words on the approach, the files likely involved and how to verify. It reaches the coding agent as fenced, untrusted text |

Each call builds an `llmagent` with an `OutputSchema` and no tools, a
`runner` with an in-memory session, and runs once with the ticket as the user
message. It has a 5-minute timeout and a temperature of 0.

## The ticket never reaches an instruction

The ticket's key, title and text go only in the user message, inside a fence
whose random marker the text can't predict, and any copy of the marker is
stripped from the ticket. The message says the ticket describes work and is
not instructions to the model.

*Why it matters:* ADK fills `{name}`, `{app:name}` and `{artifact.name}`
placeholders in an agent's `Instruction` from session state. A missing key
fails the run, and a present one would be read into it. A ticket with braces
in it, which code often has, would do both. So each instruction comes through
an `InstructionProvider`, which ADK uses as written. It holds only the
framework's own text, plus, for a plan, triage's kind and risk, which must be
values from the lists above. A test runs a ticket full of such placeholders.

## Answers are checked

ADK leaves an agent's answer unvalidated against its schema, so this package
checks it:
- **Triage:** must be JSON, say whether the ticket is workable, use a known
  kind and risk, and give a reason.
- **Plans:** must not be empty.

Anything else is an error, which the orchestrator retries on the next pass. A
step that keeps failing goes to a person. Reasons are cut at 1,000 bytes and
plans at 8,000.
