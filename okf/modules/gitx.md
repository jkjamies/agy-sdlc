---
type: Platform-Package
title: gitx
description: The git operations the worker performs itself, against a git directory the agent can't write, with every way config could run a program switched off, and the copy of each repo kept between runs.
tags: [git, hardening, worker]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/gitx
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T05:33:00Z }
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
  the work tree's `.git` now says is never read.
- Every command passes `-c core.fsmonitor=false -c core.hooksPath=/dev/null`,
  and runs with `GIT_CONFIG_NOSYSTEM=1` and `GIT_CONFIG_GLOBAL=/dev/null`.
- Diffs pass `--no-ext-diff --no-textconv --no-color` and fixed `a/` and `b/`
  prefixes, so neither config nor attributes change their output.

`Repo.Env()` gives a child process, such as a check or the CodeRabbit CLI,
the same trusted directory and settings through its environment.

## Operations

| Function | Does |
|---|---|
| `Clone(ctx, url, branch, repo)` | the shallow clone. Only this call passes the SSH agent through, for the clone itself: `SSH_AUTH_SOCK` and `SSH_AGENT_PID`, and nothing else. A test clones a local repository and holds it to one commit of one branch, with the git directory apart |
| `HeadSHA(ctx)` | the commit HEAD points at, in the trusted directory |
| `Changed(ctx, base)` | every path that differs from `base`, whether committed, staged or not, plus untracked files that aren't ignored. Renames show as a deletion and an addition, so both paths are checked |
| `Patch(ctx, base)` | stages everything and returns a binary diff against `base`, with its file list |
| `Blob(ctx, rev, path)` | a file's content at `rev`, or nothing when no file is there. It uses literal pathspecs, so a name like `:/x` is a name rather than pathspec magic |

Ignored files appear in none of these, which is why the worker also
fingerprints protected paths on disk ([run package](/modules/run.md)).

## The copy kept of each repo

`Copies.Clone(ctx, url, branch, repo)` is what the worker clones with
([worker](/modules/worker.md)). It does what `Clone` does, one commit of one
branch into the run's own git directory, through a copy of the repository
kept between runs, so a run fetches only what changed since the last one.

- **Where:** each copy is a bare, shallow repository in `<state>/copies/`,
  named for the repository and a hash of its URL, under the state root,
  out of agy's reach. Removing one is safe: the next run makes it again.
- **One run at a time** uses a copy, under its lock, `copy-<name>`
  ([lock](/modules/lock.md)).
- **Before each run:**
  1. The copy is made if it is missing, or if what is there isn't a real
     directory holding a repository, such as a link.
  2. Its config is written afresh, and its alternates and grafts removed.
  3. One commit of the branch is fetched by URL into the branch's own ref,
     forced, with the SSH agent passed through as for `Clone`.
  4. The run's clone is made from the copy through a `file://` URL, so git
     copies each object through its transport, checking it against its
     name.
  5. The clone's `origin` is set back to the URL, for whatever asks the
     checkout where it came from, such as the CodeRabbit CLI.
  6. The clone's HEAD must be the commit the fetch brought.
- **Anything wrong makes the copy again:** when any step fails, the copy
  is removed and every step runs once more from scratch, which is what a
  fresh clone does.

*Why nothing in the copy is trusted:* the repo's checks run as the same user
as the worker, so they could have written the copy between runs. A config
could name a program for git to run, or redirect the fetch with
`insteadOf`; alternates could send git to other objects; an object could
hold other content than its name says; the branch could point elsewhere.
The fresh config, the forced fetch, the checked transport and the
commit's check answer those, and tests plant each of them. The run still
gets a git directory of its own, as before, so nothing of the copy's but
checked objects reaches it.
