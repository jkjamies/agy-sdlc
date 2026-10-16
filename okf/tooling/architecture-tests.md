---
type: Tooling
title: Architecture tests
description: The Go tests that hold the module's import graph to its rules, through go list, covering which packages may use ADK and genai, why the worker links only the standard library and this module, what the agent's run, the page and the data packages never link, that every package has tests, and that the runbook names every command.
tags: [architecture, dependencies, tests]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/archcheck
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T02:33:00Z }
---

# Architecture tests

`internal/archcheck` asks the go command which packages each build uses,
with `go list -deps`, for macOS and for Linux, and holds three rules. It sees
what the compiler sees, so no directory name, symlink, build tag or
third-party module can hide an import. `go test ./...` runs it, and so does
[CI](/tooling/ci-gates.md); it needs the `go` command on the path.

| Test | Rule |
|---|---|
| `TestOnlyTheLLMLayerImportsADKOrGenai` | in this module, only [models](/modules/models.md) and [triage](/modules/triage.md) import `google.golang.org/adk` or `google.golang.org/genai` |
| `TestTheWorkerLinksOnlyTheStandardLibraryAndThisModule` | everything `cmd/agy-worker` links is the standard library or this module, and none of it is models or triage; a failure names the chain of imports |
| `TestNothingImportsACommand` | no package imports anything under `cmd/` |
| `TestNoPackageLinksWhatItMustNot` | through anything they link: the agent ([agy](/modules/agy.md)), its [run](/workflows/run.md) and the [worker](/modules/worker.md)'s loop link no GitHub client, login, App config, publisher or flow; the [page](/modules/page.md) links no GitHub client, login, App config, git, agent, run or process starter; and the data packages, task, store, queue, repoconfig and ghname, start no program |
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

## Lint rules of the module's own

`internal/lintcheck` reads every Go file but the tests with the Go parser,
and holds what the Go conventions say of processes:
`TestEveryProgramStartsWithAContextAndNoShell` refuses an `exec.Command`,
which can't be stopped, and an `exec.CommandContext` that starts a shell,
`sh`, `bash`, `zsh`, `dash` or `/usr/bin/env` by name, which would parse a
command line of its own. It finds `os/exec` under any name a file imports
it as. When it came in, it found three: the editor `edit` opens, and
`launchctl` and `osascript` in `start`, which now each have a context.

## The code against its docs

`TestTheRunbookListsEveryCommandAndNoOther`, in each command's package,
reads the Commands tables of [Running it](/tooling/operations.md): every
command the binary takes is listed, every listed one is a command, and the
usage names each. A command added, renamed or dropped without its row
fails.
