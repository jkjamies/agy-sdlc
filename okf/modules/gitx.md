---
type: Platform-Package
title: gitx
description: The git operations the worker performs itself, against a git directory the agent can't write, with every way config could run a program switched off.
tags: [git, hardening, worker]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/gitx
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T07:57:53Z }
---

# gitx

The agent never writes to git. It leaves its change in the working tree, and
the worker reads and packages it with `internal/gitx`.

## Why the git directory is elsewhere

The agent can write anything in the work tree, including a `.git` file or
directory, and the worker's git runs outside agy's sandbox. A planted
`.git/config` with `core.fsmonitor` or `diff.external` would run a program the
next time the worker ran `git status`. So:

- `Clone` makes a shallow clone of one branch with `--separate-git-dir`,
  putting the git directory under the state root, which the agent can't write.
- Every command names `--git-dir` and `--work-tree` explicitly, so whatever
  the work tree's `.git` now says is never read. `Reach`, which reads a
  remote with no checkout, names `GIT_DIR=/dev/null`: `ls-remote` would
  otherwise read the config of a repository around its working directory,
  where `clone` doesn't look for one.
- Every command passes `-c core.fsmonitor=false -c core.hooksPath=/dev/null`,
  and runs with `GIT_CONFIG_NOSYSTEM=1` and `GIT_CONFIG_GLOBAL=/dev/null`.
- Diffs pass `--no-ext-diff --no-textconv --no-color` and fixed `a/` and `b/`
  prefixes, so neither config nor attributes change their output.

`Repo.Env()` gives a child process, such as a check or the CodeRabbit CLI,
the same trusted directory and settings through its environment.

## Operations

| Function | Does |
|---|---|
| `Clone(ctx, url, branch, repo)` | the shallow clone. It and `Reach` alone pass the SSH agent through, to reach the remote: `SSH_AUTH_SOCK` and `SSH_AGENT_PID`, and nothing else. A test clones a local repository and holds it to one commit of one branch, with the git directory apart |
| `Reach(ctx, url, branch)` | that `url` can be read, and has `branch`, read as `Clone` reads it: with the SSH agent alone, no git config, and a branch of exactly that name. `ls-remote` matches the ends of names, so `refs/x/refs/heads/main` would answer for `main`, and a pattern for any branch. A missing branch is `ErrNoBranch`. The doctor's check of each repo's remote ([doctor](/modules/doctor.md)) |
| `Redacted(url)` | `url` with any user and password hidden, for a message. A failed command's error names its arguments this way, as git hides them in what it says itself |
| `HeadSHA(ctx)` | the commit HEAD points at, in the trusted directory |
| `Changed(ctx, base)` | every path that differs from `base`, whether committed, staged or not, plus untracked files that aren't ignored. Renames show as a deletion and an addition, so both paths are checked |
| `Patch(ctx, base)` | stages everything and returns a binary diff against `base`, with its file list |
| `Blob(ctx, rev, path)` | a file's content at `rev`, or nothing when no file is there. It uses literal pathspecs, so a name like `:/x` is a name rather than pathspec magic |

Ignored files appear in none of these, which is why the worker also
fingerprints protected paths on disk ([run package](/modules/run.md)).
