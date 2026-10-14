---
type: Tooling
title: Architecture tests
description: The Go tests that hold the module's import graph to its rules, covering which packages may use ADK and genai, why the worker links neither, and that no package imports a command.
tags: [architecture, dependencies, tests]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/archcheck
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T23:45:00Z }
---

# Architecture tests

`internal/archcheck` reads the imports of every non-test Go file in the
module with `go/parser`, and holds three rules. `go test ./...` runs them, and
so does [CI](/tooling/ci-gates.md):

| Test | Rule |
|---|---|
| `TestOnlyTheLLMLayerImportsADKOrGenai` | only [models](/modules/models.md) and [triage](/modules/triage.md) import `google.golang.org/adk` or `google.golang.org/genai` |
| `TestTheWorkerNeverLinksTheLLMLayer` | `cmd/agy-worker` can't reach either package through any chain of imports inside the module, and a failure names the chain |
| `TestNothingImportsACommand` | no package imports anything under `cmd/` |

*Why the worker stays clear:* the worker runs code the agent wrote, as its
own user. ADK brings a large tree of modules with it, which the orchestrator
needs and the worker doesn't. Keeping it out of the worker's binary keeps
that binary to the standard library, the code this repo reviews itself
([Go conventions](/standards/go-conventions.md)).
