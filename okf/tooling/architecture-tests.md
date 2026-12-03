---
type: Tooling
title: Architecture tests
description: The Go tests that hold the module's import graph to its rules, through go list, covering symmetric platform/agent/hydrator/planner/worker/validator/publisher/orchestrator/check directory-prefix layer isolation and least-privilege GitHub adapter boundaries, which packages may use ADK and genai, why the worker links only the standard library and non-LLM packages, what the agent's run, hydrator, validator, page and data packages never link, that every package has tests, and that the runbook names every command.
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
with `go list -deps`, for macOS and for Linux, and holds four rules. It sees
what the compiler sees, so no directory name, symlink, build tag or
third-party module can hide an import. `go test ./...` runs it, and so does
[CI](/tooling/ci-gates.md); it needs the `go` command on the path.

| Test | Rule |
|---|---|
| `TestOnlyTheLLMLayerImportsADKOrGenai` | in this module, only `internal/agent/models` ([models](/modules/models.md)), `internal/agent/adk` ([adk](/modules/adk.md)), and `internal/agent/adk/mcp` import `google.golang.org/adk` or `google.golang.org/genai` (in production or tests), only `internal/agent/models` imports `cloud.google.com/go/auth`, only `internal/agent/adk/mcp` imports `github.com/modelcontextprotocol/go-sdk`, no package imports any other third-party module, `go.mod` directly requires only `google.golang.org/adk/v2`, `google.golang.org/genai`, `cloud.google.com/go/auth`, and `github.com/modelcontextprotocol/go-sdk`, and `scripts/okf/go.mod` directly requires only `gopkg.in/yaml.v3` |
| `TestTheWorkerLinksOnlyTheStandardLibraryAndThisModule` | everything `cmd/agy-worker` links is the standard library or this module, and none of it is `internal/agent/models`, `internal/agent/adk`, or `internal/agent/adk/mcp` (`internal/agent/agy` is allowed; `internal/agent/agy/mcp` is banned by `TestNoPackageLinksWhatItMustNot`); a failure names the chain of imports |
| `TestNothingImportsACommand` | every package lives under `cmd/`, `internal/`, `scripts/` or `tools/` (`cmd/` and `tools/` are `package main`, `internal/` and `scripts/` are not), every `internal/` package lives under `internal/platform/`, `internal/agent/`, `internal/hydrator/`, `internal/planner/`, `internal/worker/`, `internal/validator/`, `internal/publisher/`, `internal/orchestrator/` or `internal/check/`, no package (in production or tests) imports anything under `cmd/` or `tools/`, and `tools/` imports only the standard library |
| `TestLayerBoundaries` | across production and test dependency graphs for macOS and Linux: `internal/platform/` links only the standard library and `internal/platform/` (zero third-party deps), with non-GitHub `internal/platform/` packages banned from linking `internal/platform/{githubapp,githubauth,app}`; `internal/agent/agy` links only the standard library and non-GitHub `internal/platform/` (zero third-party deps), `internal/agent/agy/mcp` links only the standard library, `internal/agent/agy`, and non-GitHub `internal/platform/` (zero third-party deps), and other `internal/agent/` packages (`internal/agent/models`, `internal/agent/adk`, `internal/agent/adk/mcp`) link only the standard library, `internal/agent/`, non-GitHub `internal/platform/`, ADK/genai, (for `internal/agent/models` only) `cloud.google.com/go/auth`, and (for `internal/agent/adk/mcp` only) `github.com/modelcontextprotocol/go-sdk`; `internal/hydrator/` links only the standard library, `internal/hydrator/`, and non-GitHub `internal/platform/` (zero `internal/agent/*` or third-party deps); `internal/planner/` links only the standard library, `internal/planner/`, and non-GitHub `internal/platform/` (zero `internal/agent/*` or ADK/genai); `internal/validator/` links only the standard library, `internal/validator/`, and non-GitHub `internal/platform/` (never `internal/agent/*`); `internal/worker/` links only the standard library, `internal/worker/`, and non-GitHub `internal/platform/` (never `internal/agent/*` or ADK/genai), except `internal/worker/run` may directly import `internal/validator/` (and `internal/worker/worker` and `internal/worker/workercli` may reach `internal/validator/` only transitively through `internal/worker/run`); `internal/publisher/` links only the standard library, `internal/publisher/` and `internal/platform/`; `internal/orchestrator/doctor` links only the standard library and non-GitHub `internal/platform/` (zero `internal/agent/*` or ADK/genai); `internal/orchestrator/` links only the standard library, `internal/orchestrator/`, `internal/platform/`, `internal/hydrator/`, `internal/planner/`, and `internal/publisher/` (zero direct or transitive `internal/agent/*`, third-party deps, `internal/worker/`, or `internal/validator/`); `internal/orchestrator/page` is banned from `internal/platform/{githubapp,githubauth,app}`, `internal/hydrator/`, and `internal/agent/`; and nothing outside `internal/check/` links `internal/check/` |
| `TestNoPackageLinksWhatItMustNot` | through anything they link in production: the agents ([agy](/modules/agy.md), [adk](/modules/adk.md), `internal/agent/{agy,adk}/mcp`), [run](/workflows/run.md), [workspace](/modules/workspace.md), [turn](/modules/turn.md), [validator](/modules/validator.md), [planner](/modules/planner.md), [doctor](/modules/doctor.md), and the [worker](/modules/worker.md)'s loop link no GitHub client, login, App config, hydrator, publisher, flow, orchestrator, ticket client or notifier; `cmd/agy-worker` links no `internal/agent/agy/mcp`, `internal/agent/adk`, `internal/agent/adk/mcp`, `internal/agent/models`, `internal/hydrator/hydrator`, `internal/planner/planner`, or `internal/orchestrator/orchestrator`; `cmd/adk-worker` links no GitHub adapters, publisher flows, `internal/agent/agy`, `internal/agent/agy/mcp`, `internal/agent/adk/mcp`, `github.com/modelcontextprotocol/go-sdk/mcp`, or `internal/orchestrator/orchestrator`; `internal/hydrator/hydrator`, `internal/planner/planner`, `internal/orchestrator/doctor`, `internal/worker/`, and `internal/validator/` link none of `internal/agent/agy`, `internal/agent/agy/mcp`, `internal/agent/adk`, `internal/agent/adk/mcp`, or `internal/agent/models` (only [agentrt](/modules/agentrt.md)); `internal/agent/{agy,adk,models}` never link `internal/planner/planner`, `internal/orchestrator/doctor`, or `internal/agent/{agy,adk}/mcp`; [hydrator](/modules/hydrator.md) links no GitHub client, login, App config, publisher, planner, worker, validator, orchestrator, store, ticket client, notifier or page; the [page](/modules/page.md) links no GitHub client, login, App config, hydrator, git, agent, run or process starter; and the data, path-layout, scanner, sandbox-profile and HTTP client packages (`platform/{agentrt,buildinfo,ctxbundle,ghname,githubapp,layout,queue,repoconfig,secretscan,task}`, `worker/seatbelt`, `orchestrator/{store,tickets,usage}`) start no program |
| `TestEveryPackageHasTests` | every package has a test file, so the [coverage gate](/tooling/ci-gates.md) measures each |

*Why the worker stays clear:* the worker runs code the agent wrote, as its
own user. ADK brings a large tree of modules with it, which the orchestrator
needs and the worker doesn't. Keeping the worker's binary to the standard
library and this repo keeps it to code the repo reviews itself
([Go conventions](/standards/go-conventions.md)). The orchestrator links the
same loop, [worker](/modules/worker.md), to run the tasks itself on a
single-user machine (`serve --shared-user`). There the process that runs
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
command the binary takes is listed, every listed one is a command, and the
usage names each. A command added, renamed or dropped without its row
fails.
