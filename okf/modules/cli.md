---
type: Package
title: CLI
description: The agy-worker and agy-orchestrator binaries, covering commands, shared flags, the credential guard, live CLI request IPC, schemas, and exit codes.
tags: [cli, configuration, credentials]
resource: cmd/agy-worker
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
  - { by: agent:antigravity, at: 2026-11-16T20:50:00Z }
---

# CLI

`cmd/agy-worker` is one binary with four commands, and `version`:
- [run](/workflows/run.md);
- [publish](/workflows/publish.md);
- [resolve](/workflows/resolve.md);
- `serve`, which runs tasks from the orchestrator's queue
  ([orchestrate](/workflows/orchestrate.md)).

`publish` and `resolve` are thin wrappers over [flow](/modules/flow.md),
and `run` and `serve` over [worker](/modules/worker.md).

## `cmd/agy-orchestrator`

`cmd/agy-orchestrator` is the control-plane binary (32 subcommands; full table
in [Running it](/tooling/operations.md)), organized across cohesive files
including `main.go`, `account.go`, `serve.go`, `start.go`, `config.go`, `configs.go`,
`repo.go`/`repo_infer.go`/`repo_review.go`/`repo_sync.go`, `setup.go`/`setup_jira.go`/`setup_repos.go`/`setup_state.go`,
`show.go`/`show_format.go`/`show_passes.go`, `records.go`, `usage.go`,
`hydratorcmd.go`, `teamscmd.go`, `doctor.go`, `cancel.go`, `model.go`,
`schedule.go`, `page.go`, and `requests.go`:
- Shared flags: `--orchestrator` (`~/.agy-sdlc/orchestrator.json`), `--app`
  (`~/.agy-sdlc/github-app.json`, with per-account files in `accounts/*.json`
  beside it), `--github-login`, `--state`
  (`~/.agy-sdlc/orchestrator`), `--outputs` (`~/.agy-sdlc/state`), and
  `--queue` (`~/.agy-sdlc/queue`).
- With `serve --shared-user`, it runs the worker's slot loop in its own process
  and wires headless `planner.Agy` + shared-checkout hydration; `serve` and
  `start` also take `--concurrency` (`1..8`, default `3`) even **without**
  `--shared-user` to bound async `ModelPool` calls.
- Its `account` (`list`, `add`, `set`, `remove`), `repo` (`set` including
  `--review-provider`, `--coderabbit-pr`, and `--coderabbit-min-severity`,
  `infer`, `issues`, `coderabbit`, `coderabbit-deep`, `coderabbit-verify`,
  `verify` including `--url`, `--allowed-origin`, and `--viewport`, `sync`),
  `verifier` (`status` / `set` with `--provider maestro|playwright`; unset `--record-video` defaults to off globally and failures-only on verification retries),
  `app set` (shared defaults in `github-app.json`), `jira`, `teams`,
  `schedule`, `hydrator`, `model` (`set` including `--route`, `--triage`,
  `--plan`, `--review`, `--hydrator`, `--verify`), `edit` (`app`, `account ID`, `orchestrator`),
  `agy-rules`, and `notify` commands manage configuration with Setup page parity
  (`cmd/agy-orchestrator/parity_test.go`, `cmd/agy-orchestrator/setup_verify_test.go`).
- Live CLI actions (`approve`, `retry`, `pause`, `cancel`, `drop`, `adopt`,
  `model pick`) submit requests into `<state>/requests/` when `serve` holds the
  orchestrator lock, so `serve` executes them cleanly between passes and writes
  the answer back for the CLI to print.
- `show` reads [flow](/modules/flow.md) outputs (`Dirs.Left` and `Dirs.Passes`)
  to display pass-scoped ascending `1..N` per-round checks, failed check log
  tails, and CodeRabbit review findings matching [page](/modules/page.md).

## Shared flags

| Flag | Default | Meaning |
|---|---|---|
| `--work` | `~/.agy-sdlc/work` | checkouts; agy may write here and nowhere else |
| `--state` | `~/.agy-sdlc/state` | git directories, outputs, task files and locks; never inside `--work` |
| `--app` | `~/.agy-sdlc/github-app.json` | the App config |
| `--sandbox` | `true` | run agy with `--sandbox` (`run` and `serve`) |
| `--shared-user` | `false` | let `run` or `serve` start although its user can read the owner's GitHub login, on a single-user machine; `agy-orchestrator serve` takes it too, to run the tasks itself |
| `--keep-checkout` | `false` | for `run` and `serve`: leave each task's checkout in place after its run, for debugging |
| `--concurrency` | `3` | for `agy-worker serve`: parallel isolated worker slots (`1..8`); `agy-orchestrator serve` and `start` accept it with or without `--shared-user` (bounding async `ModelPool` calls, and with `--shared-user` also worker task slots) |
| `--idle` | `30s` | for `agy-worker serve`: idle poll interval when no tasks are pending |
| `--once` | `false` | for `agy-worker serve`: run at most one task and exit |
| `--orchestrator` | beside `--app` | for `agy-worker publish` and `resolve`: `orchestrator.json` path for per-repo account bindings and overrides |
| `--account` | repo's bound account | for `agy-worker publish` and `resolve`: GitHub account ID (auto-resolved from `repo_config.account`, PR record, or `orchestrator.json` when omitted; fails closed on unbound/ambiguous repos) |
| `--task` | none | for `run` and `publish`: path to the JSON [task](/modules/task.md) file |
| `--repo` / `--pr` | none | for `resolve`: target repo (`NAME` or `OWNER/REPO`) and pull request number |
| `--queue` | `~/.agy-sdlc/queue` | the queue `serve` takes tasks from, when the worker and the orchestrator run as one user |
| `--connect` | none | for `serve`: the orchestrator's worker socket, when it runs as another user; instead of `--queue` ([queue](/modules/queue.md)). It needs `--owner-login` |
| `--owner-login` | none | the owner's GitHub login file, when this user isn't the orchestrator's: the guard refuses to start if this user can read it |
| `--outputs` | `--state` | for `publish` and `resolve`: the worker's state root, to read results from when it is not the publisher's own |
| `--sync` | `false` | for `resolve`: skips the conflict settle window on `CONFLICTING` pull requests unless the base commit is missing or matches the head, is already in `synced_base` or already an ancestor of the head, or bundled unanswered threads, failing checks, or top-level owner comments hit `max_rounds`; on non-conflicting and draft pull requests without unanswered threads, failing checks, or top-level owner comments, plans a base-sync and harmonization round only when behind `base_ref` with a known, unsynced base commit and a `mergeable` state other than `UNKNOWN`; when unanswered threads, failing checks, or top-level owner comments exist, plans a fix round (up to `max_rounds`), adding a base sync only when the pull request is behind `base_ref` with a known, unsynced base commit and a `mergeable` state other than `UNKNOWN` ([resolve](/workflows/resolve.md)) |

## The credential guard

The App config, at `--app`, is described in [app](/modules/app.md).

Before anything else, `run` and `serve` check whether their user can open any
GitHub credential of the owner's:
- the login named by `--owner-login`;
- every account's login file and adjacent `token-repos-<id>.json` cache across
  `accounts/*.json` beside `--app` (where `~` means the home of whoever owns
  the config), plus any `github-user*.json` files under `~/.agy-sdlc/secrets/`.

If it can, they refuse to start unless `--shared-user` is set, and with the
flag they warn each time one starts. With `--connect`, the worker runs as a
user that can't read the owner's App config, so `--owner-login` is
required. *Why:* they execute code the agent wrote, so a credential they can
read is one that code can read ([Security](/standards/security.md)).
`agy-orchestrator serve --shared-user` has no guard to pass, since it acts
with the login: the flag is its opt-in, and it warns the same way, naming
what `ReadableSecret` finds ([app](/modules/app.md)). Each queued task carries
its own resolved `repo_config` ([task](/modules/task.md)), so the worker reads
no repo config files from disk.

## Which build

Both binaries take `version`, or `--version`: the version a release stamps
in with `-ldflags "-X main.version=<tag>"`, `dev` for a build from source,
then the commit, its time and the Go version where the build recorded
them, with a commit built from a changed tree marked modified
([buildinfo](/modules/buildinfo.md), [Releases](/tooling/releases.md)).

## Schemas and exit codes

`worker.Worker.Execute` (used by `agy-worker run`, `agy-worker serve`, and
`agy-orchestrator serve --shared-user`) writes the [agy](/modules/agy.md)
report schema for the task's kind to `<state>/schemas/slot-<slot>-<schema>.json`
and passes its path to agy. Every command exits `0` when done, `2` when a
person is needed, `3` when `run` ends `unreviewed`, and `1` when it failed.
