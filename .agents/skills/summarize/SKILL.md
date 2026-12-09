---
name: summarize
description: Generate a structured briefing on the whole system, a workflow, a package, a standard, or a tooling concept, driven by the okf/ knowledge bundle. Use for onboarding, context-switching, or before reviewing unfamiliar code.
---

# Summarize

Generate a structured briefing about `agy-sdlc` or one of its parts. The `okf/` bundle is the source — read it first, then confirm against source code.

**Parameters**: target (optional — omit for the whole system; else a workflow, package, standard, or tooling concept name)

**Usage examples**:
```text
/summarize              # whole-system overview
/summarize orchestrate  # one workflow (orchestrate, run, publish, resolve)
/summarize tickets      # one package (any file in okf/modules/)
/summarize security     # one standard (security, go-conventions, okf-format)
/summarize operations   # one tooling concept (any file in okf/tooling/)
```

## Reading order

| Target | Read, in order |
|---|---|
| Whole system | `okf/index.md` → `okf/orientation/what-this-is.md` → `okf/orientation/how-work-flows.md` → `okf/workflows/index.md` → `okf/modules/index.md` |
| Workflow (e.g. `orchestrate`) | `okf/workflows/<name>.md` → every concept it links → its bound `resource` package under `internal/` |
| Package (e.g. `tickets`) | `okf/modules/<name>.md` → the concepts it links → its source under `internal/<layer>/<name>/` or `cmd/` |
| Standard (e.g. `security`) | `okf/standards/<name>.md` → the concepts it links → one code example proving the rule is live |
| Tooling (e.g. `ci-gates`) | `okf/tooling/<name>.md` → its bound `resource` file or directory |

Unknown target? List `okf/workflows/`, `okf/modules/`, `okf/standards/`, and `okf/tooling/`, pick the closest match, and say which you picked.

## Output shape

Every briefing answers four things, in this order:

```markdown
# Summary: {target}

## What it is
[1–3 sentences: purpose, why it exists]

## How it works
[The mechanism: state transitions, loop steps, or the rule and its enforcement]

## Key contracts
[What other parts rely on: inputs/outputs, trust boundaries, invariants,
 gates it must pass — cite the okf/ concept that owns each contract]

## Where the code lives
[Repo-relative paths: source dirs, tests, the enforcing archcheck/lintcheck test if any]
```

## Key Rules

- **Bundle first, code second** — `okf/` is canonical; if code contradicts it, report the drift explicitly so the concept can be corrected (`okf/standards/okf-format.md`).
- **Cite, don't copy** — link `okf/` paths for detail instead of restating whole documents.
- **Read, don't guess** — never summarize from memory; every claim traces to a file you opened this session.
- Read-only skill: it produces a briefing, never edits.
