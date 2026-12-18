---
type: Tooling
title: Architecture tests
description: The Go tests that hold the module's import graph to its rules, through go list, covering symmetric platform/hydrator/planner/worker/validator/publisher/orchestrator/check directory-prefix layer isolation and least-privilege GitHub adapter boundaries, which packages may use ADK and genai, why the worker links only the standard library and non-LLM packages, what the agent's run, hydrator, validator, page and data packages never link, that every package has tests, and that the runbook names every command.
tags: [architecture, dependencies, tests]
resource: internal/check/archcheck
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T03:51:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# Architecture tests

`internal/check/archcheck` asks the go command which packages each build uses,
with `go list -deps`, for macOS and for Linux, and holds six rules (five across
both `darwin` and `linux`, plus `TestEveryPackageHasTests` on the host OS). It sees
what the compiler sees, so no directory name, symlink, build tag or
third-party module can hide an import. `go test ./...` runs it, and so does
[CI](/tooling/ci-gates.md); it needs the `go` command on the path.

```mermaid
flowchart TB
    CMD_O["cmd/agy-orchestrator<br/>(links worker only at binary level for --shared-user)"]
    CMD_W["cmd/agy-worker<br/>(stdlib + module only; zero ADK/genai)"]
    ORCH["internal/orchestrator/*<br/>(never links worker/ or validator/)"]
    PAGE["internal/orchestrator/page<br/>(no GitHub, hydrator, planner, publisher, gitx, agy, proc, os/exec)"]
    PUB["internal/publisher/{flow,publish,resolve}"]
    PLAN["internal/planner/{planner,models}<br/>(ONLY packages importing ADK v2 / genai; no GitHub)"]
    HYD["internal/hydrator/hydrator<br/>(no GitHub, planner, publisher, worker, orchestrator)"]
    WORK["internal/worker/{worker,run,workspace,turn,seatbelt}<br/>(no GitHub; only run imports validator)"]
    VAL["internal/validator/validator<br/>(no GitHub)"]
    GH["internal/platform/{app,githubapp,githubauth}<br/>(restricted to publisher, orchestrator excl. page, cmd)"]
    PLAT["internal/platform/* (non-GitHub)"]

    CMD_O --> ORCH & WORK
    CMD_W --> WORK & PUB
    ORCH --> PUB & PLAN & HYD & GH & PLAT
    PAGE --> PLAT
    PUB --> GH & PLAT
    PLAN & HYD & VAL --> PLAT
    WORK --> VAL & PLAT
```

| Test | Rule |
|---|---|
| `TestOnlyTheLLMLayerImportsADKOrGenai` | in this module, only `internal/planner/models` ([models](/modules/models.md)) and `internal/planner/planner` ([planner](/modules/planner.md)) import `google.golang.org/adk` or `google.golang.org/genai` (in production or tests), no package imports any other third-party module, `go.mod` directly requires only `google.golang.org/adk/v2` and `google.golang.org/genai`, and `scripts/okf/go.mod` directly requires only `gopkg.in/yaml.v3` |
| `TestTheWorkerLinksOnlyTheStandardLibraryAndThisModule` | everything `cmd/agy-worker` links is the standard library or this module, and none of it is `internal/planner/models` or `internal/planner/planner`; a failure names the chain of imports |
| `TestNothingImportsACommand` | every package lives under `cmd/`, `internal/`, `scripts/` or `tools/` (`cmd/` and `tools/` are `package main`, `internal/` and `scripts/` are not), every `internal/` package lives under `internal/platform/`, `internal/hydrator/`, `internal/verifier/`, `internal/planner/`, `internal/worker/`, `internal/validator/`, `internal/publisher/`, `internal/orchestrator/` or `internal/check/`, no package (in production or tests) imports anything under `cmd/` or `tools/`, and `tools/` imports only the standard library |
| `TestLayerBoundaries` | across production and test dependency graphs for macOS and Linux: `internal/platform/` links only the standard library and `internal/platform/`, with non-GitHub `internal/platform/` packages banned from linking `internal/platform/{githubapp,githubauth,app}`; `internal/hydrator/` links only the standard library, `internal/hydrator/`, and `internal/platform/` (excluding `githubapp`, `githubauth`, `app`); `internal/verifier/` links only the standard library, `internal/verifier/`, and `internal/platform/` (excluding `githubapp`, `githubauth`, `app`); `internal/planner/` links only `internal/planner/` and `internal/platform/` (excluding `githubapp`, `githubauth`, `app`) plus ADK/genai; `internal/validator/` links only the standard library, `internal/validator/` and `internal/platform/` (excluding `githubapp`, `githubauth`, `app`); `internal/worker/` links only the standard library, `internal/worker/` and `internal/platform/` (excluding `githubapp`, `githubauth`, `app`), except `internal/worker/run` may directly import `internal/validator/` and `internal/verifier/` (and `internal/worker/worker` may reach them only transitively through `internal/worker/run`); `internal/publisher/` links only the standard library, `internal/publisher/` and `internal/platform/`; `internal/orchestrator/` links only `internal/orchestrator/`, `internal/platform/`, `internal/hydrator/`, `internal/planner/`, and `internal/publisher/` within the module (never `internal/worker/` or `internal/validator/`); `internal/orchestrator/page` is banned from `internal/platform/{githubapp,githubauth,app}`, `internal/hydrator/`, `internal/verifier/`, `internal/publisher/`, and `internal/planner/`; and nothing outside `internal/check/` links `internal/check/` |
| `TestNoPackageLinksWhatItMustNot` | through anything they link in production: the agent ([agy](/modules/agy.md)), its [run](/workflows/run.md), [workspace](/modules/workspace.md), [turn](/modules/turn.md), [validator](/modules/validator.md), and the [worker](/modules/worker.md)'s loop link no GitHub client, login, App config, hydrator, planner/models, publisher, flow, orchestrator, ticket client or notifier; [planner](/modules/planner.md) and [models](/modules/models.md) link no GitHub client, login, App config, hydrator, publisher, flow, worker, validator, orchestrator, store, ticket client or notifier; [hydrator](/modules/hydrator.md) and [verifier](/modules/verifier.md) link no GitHub client, login, App config, publisher, planner/models, worker, validator, orchestrator, store, ticket client, notifier or page; the [page](/modules/page.md) links no GitHub client, login, App config, hydrator, verifier, planner/models, publisher/flow, git, agent, run or process starter (`proc`/`os/exec`); and the data, path-layout, scanner, sandbox-profile and HTTP client packages (`platform/{buildinfo,ctxbundle,ghname,githubapp,layout,queue,repoconfig,secretscan,task,uiverify}`, `worker/seatbelt`, `orchestrator/{store,tickets,usage}`) start no program |
| `TestEveryPackageHasTests` | every package has a test file (checked via `go list` on the host OS), so the [coverage gate](/tooling/ci-gates.md) measures each |

*Why the worker stays clear:* the worker runs code the agent wrote, as its
own user. ADK brings a large tree of modules with it, which the orchestrator
needs and the worker doesn't. Keeping the worker's binary to the standard
library and this repo keeps it to code the repo reviews itself
([Go conventions](/standards/go-conventions.md)). Only the `cmd/agy-orchestrator`
binary (never `internal/orchestrator/...`) links [worker](/modules/worker.md),
to run tasks in-process on a single-user machine (`serve --shared-user`). There
the process that runs
agent code holds the login anyway, so the line that matters is the separate
worker's, for a user of its own.

*Why two systems:* a file can be built for one system only, and import what
the others' files don't. The worker runs on macOS; CI and Cloud Run are
Linux.

*Proven by planting:* each rule failed on a scratch copy with a planted
violation: a package under a `docs` directory, a third-party module that
imports genai, a symlinked package directory, and a Linux-only file. The
links rule failed, naming the chain, on a repoconfig that imports the GitHub
client, and on a page that imports `os/exec`.

*Why those links:* the [Security](/standards/security.md) standard says the
agent never holds a token and the worker only reads the tree, and the page
acts only through what `serve` hands it. A rule on what each package links,
through everything it links, holds that in the build itself: the run linked
the GitHub client once, through repoconfig's login check, until that moved
to [ghname](/modules/ghname.md).

## Lint rules

How the code is written, past what it links, is held by `internal/check/lintcheck`:
Google's Go Style Guide, where a parser can hold it, and the module's own
rules, such as no program started through a shell ([Lint rules](/tooling/lint-rules.md)).

## The code against its docs

`TestTheRunbookListsEveryCommandAndNoOther`, in each command's package,
reads the Commands tables of [Running it](/tooling/operations.md): every
command the binary takes (and every `repo` subcommand on `agy-orchestrator`) is
listed, every listed one is a command, and `usageText` / `repoUsage` name each.
A command added, renamed or dropped without its row fails. Alongside it,
`cmd/agy-orchestrator/parity_test.go` verifies CLI↔Setup-page parity.
