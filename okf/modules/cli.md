---
type: Platform-Package
title: CLI
description: The agy-worker binary, covering its commands, shared flags, the key guard, schemas and exit codes.
tags: [cli, configuration, github-app]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/cmd/agy-worker
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T02:40:43Z }
---

# CLI

`cmd/agy-worker` is one binary with four commands:
- [run](/workflows/run.md);
- [publish](/workflows/publish.md);
- [resolve](/workflows/resolve.md);
- `serve`, which runs tasks from the orchestrator's queue
  ([orchestrate](/workflows/orchestrate.md)).

`publish` and `resolve` are thin wrappers over [flow](/modules/flow.md).
The orchestrator, `cmd/agy-orchestrator`, calls the same functions.

## Shared flags

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `config/repos` | the [repo configs](/modules/repoconfig.md) |
| `--work` | `~/.agy-sdlc/work` | checkouts; agy may write here and nowhere else |
| `--state` | `~/.agy-sdlc/state` | git directories, outputs, task files and locks; never inside `--work` |
| `--app` | `~/.agy-sdlc/github-app.json` | the App config |
| `--sandbox` | `true` | run agy with `--sandbox` (`run` and `serve`) |
| `--shared-user` | `false` | let `run` or `serve` start although its user can read the App key, for a single-user pilot |
| `--queue` | `~/.agy-sdlc/queue` | the queue `serve` takes tasks from, when the worker and the orchestrator run as one user |
| `--connect` | none | for `serve`: the orchestrator's worker socket, when it runs as another user; instead of `--queue` ([queue](/modules/queue.md)). It needs `--owner-key` |
| `--owner-key` | none | the owner's App key, when this user isn't the orchestrator's: the key guard refuses to start if this user can read it |
| `--outputs` | `--state` | for `publish` and `resolve`: the worker's state root, to read results from when it is not the publisher's own |

## The key guard

The App config, at `--app`, is described in [app](/modules/app.md).

Before anything else, `run` and `serve` check whether their user can open
an App key: the owner's, named by `--owner-key`; the one the App config
names, where `~` means the home of whoever owns the config; or the default
at `~/.agy-sdlc/secrets/github-app.pem`. If it can, they refuse to start
unless `--shared-user` is set, and with the flag they warn on every run.
With `--connect`, the worker runs as a user that can't read the owner's App
config, so `--owner-key` is required.
*Why:* they execute code the agent wrote, so a key they can read is a key
that code can read ([Security](/standards/security.md)).

## Schemas and exit codes

`run` writes the [agy](/modules/agy.md) report schema for the task's kind to
`<state>/schemas/` and passes its path to agy. Every command exits `0` when
done, `2` when a person is needed and `1` when it failed.
