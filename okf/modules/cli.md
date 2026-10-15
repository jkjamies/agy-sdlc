---
type: Platform-Package
title: CLI
description: The agy-worker binary, covering its commands, shared flags, the credential guard, schemas and exit codes.
tags: [cli, configuration, credentials]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/cmd/agy-worker
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T20:42:00Z }
---

# CLI

`cmd/agy-worker` is one binary with four commands, and `version`:
- [run](/workflows/run.md);
- [publish](/workflows/publish.md);
- [resolve](/workflows/resolve.md);
- `serve`, which runs tasks from the orchestrator's queue
  ([orchestrate](/workflows/orchestrate.md)).

`publish` and `resolve` are thin wrappers over [flow](/modules/flow.md),
and `run` and `serve` over [worker](/modules/worker.md). The orchestrator,
`cmd/agy-orchestrator`, calls the same functions: with
`serve --shared-user`, it runs the worker's loop in its own process.

## Shared flags

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `~/.agy-sdlc/repos` | the [repo configs](/modules/repoconfig.md), one JSON file per target repo; for a worker of its own user, a folder it can read but not write |
| `--work` | `~/.agy-sdlc/work` | checkouts; agy may write here and nowhere else |
| `--state` | `~/.agy-sdlc/state` | git directories, outputs, task files and locks; never inside `--work` |
| `--app` | `~/.agy-sdlc/github-app.json` | the App config |
| `--sandbox` | `true` | run agy with `--sandbox` (`run` and `serve`) |
| `--shared-user` | `false` | let `run` or `serve` start although its user can read the owner's GitHub login, on a single-user machine; `agy-orchestrator serve` takes it too, to run the tasks itself |
| `--keep-checkout` | `false` | for `run` and `serve`: leave each task's checkout in place after its run, for debugging |
| `--queue` | `~/.agy-sdlc/queue` | the queue `serve` takes tasks from, when the worker and the orchestrator run as one user |
| `--connect` | none | for `serve`: the orchestrator's worker socket, when it runs as another user; instead of `--queue` ([queue](/modules/queue.md)). It needs `--owner-login` |
| `--owner-login` | none | the owner's GitHub login file, when this user isn't the orchestrator's: the guard refuses to start if this user can read it |
| `--outputs` | `--state` | for `publish` and `resolve`: the worker's state root, to read results from when it is not the publisher's own |

## The credential guard

The App config, at `--app`, is described in [app](/modules/app.md).

Before anything else, `run` and `serve` check whether their user can open a
GitHub credential of the owner's:
- the login named by `--owner-login`;
- the login the App config names, where `~` means the home of whoever owns
  the config, or else the default, `~/.agy-sdlc/secrets/github-user.json`;
- an App key left from before logins, where the config names one or at
  `~/.agy-sdlc/secrets/github-app.pem`.

If it can, they refuse to start unless `--shared-user` is set, and with the
flag they warn each time one starts. With `--connect`, the worker runs as a
user that can't read the owner's App config, so `--owner-login` is
required. *Why:* they execute code the agent wrote, so a credential they can
read is one that code can read ([Security](/standards/security.md)).
`agy-orchestrator serve --shared-user` has no guard to pass, since it acts
with the login: the flag is its opt-in, and it warns the same way, naming
what `ReadableSecret` finds ([app](/modules/app.md)).

Without `--shared-user`, `run` and `serve` also refuse repo configs their
user could change:
- the folder at `--config`, and each config in it, must belong to another
  user and be closed to this one, and no config may be a link;
- no folder above it may let this user replace it. Each must belong to
  another user and be closed to this one, or be sticky, as `/Users/Shared`
  is, with what it holds belonging to another user.

*Why:* the checks run as that user, so code they run could otherwise
rewrite a config the worker trusts, its checks, protected paths and
sandbox, for every later task. Read-only isn't enough, since a user may
make what it owns writable again. The default, `~/.agy-sdlc/repos` in the
worker user's own home, is the worker's, so a worker of its own user takes
`--config` naming the owner's folder, as
[Machine setup](/tooling/machine-setup.md) says.

## Which build

Both binaries take `version`, or `--version`: the version a release stamps
in with `-ldflags "-X main.version=<tag>"`, `dev` for a build from source,
then the commit, its time and the Go version where the build recorded
them, with a commit built from a changed tree marked modified
([buildinfo](/modules/buildinfo.md), [Releases](/tooling/releases.md)).

## Schemas and exit codes

`run` writes the [agy](/modules/agy.md) report schema for the task's kind to
`<state>/schemas/` and passes its path to agy. Every command exits `0` when
done, `2` when a person is needed and `1` when it failed.
