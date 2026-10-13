---
type: Platform-Package
title: CLI
description: The agy-worker binary, covering its commands, shared flags, the App config, the key guard, schemas and exit codes.
tags: [cli, configuration, github-app]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/cmd/agy-worker
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T00:00:00Z }
---

# CLI

`cmd/agy-worker` is one binary with three commands:
[run](/workflows/run.md), [publish](/workflows/publish.md) and
[resolve](/workflows/resolve.md).

## Shared flags

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `config/repos` | the [repo configs](/modules/repoconfig.md) |
| `--work` | `~/.agy-sdlc/work` | checkouts; agy may write here and nowhere else |
| `--state` | `~/.agy-sdlc/state` | git directories, outputs, task files and locks; never inside `--work` |
| `--app` | `~/.agy-sdlc/github-app.json` | the App config |
| `--sandbox` | `true` | run agy with `--sandbox` (`run` only) |
| `--shared-user` | `false` | let `run` start although its user can read the App key, for a single-user pilot |

## The App config

```json
{
  "client_id": "Iv23li...",
  "private_key": "~/.agy-sdlc/secrets/github-app.pem",
  "owner": "<login>",
  "review_bots": ["coderabbitai[bot]"],
  "max_rounds": 3,
  "cap_label": "needs-human"
}
```

`client_id`, `private_key` and `owner` are required. `max_rounds` must be
between 1 and 10. The config isn't secret, but the key is: a key file other
users can read is refused, as ssh refuses one. The GitHub owner and repo come
from the repo config's `clone_url`, which must be a github.com URL in SSH,
`ssh://` or HTTPS form.

## The key guard

Before anything else, `run` checks whether its user can open the App key: the
one the App config names, or the default at
`~/.agy-sdlc/secrets/github-app.pem`. If it can, `run` refuses to start
unless `--shared-user` is set, and with the flag it warns on every run.
*Why:* `run` executes code the agent wrote, so a key `run` can read is a key
that code can read ([Security](/standards/security.md)).

## Schemas and exit codes

`run` writes the [agy](/modules/agy.md) report schema for the task's kind to
`<state>/schemas/` and passes its path to agy. Every command exits `0` when
done, `2` when a person is needed and `1` when it failed.
